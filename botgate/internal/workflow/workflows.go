package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cschleiden/go-workflows/backend"
	"github.com/cschleiden/go-workflows/backend/sqlite"
	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/worker"
	"github.com/cschleiden/go-workflows/workflow"
	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/internal/core"
	"github.com/SongZihuan/hbots/botgate/internal/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

// Runner is the durable core.WorkflowRunner implementation backed by
// cschleiden/go-workflows and a dedicated SQLite database (workflows.db).
// Every async Starlark workflow executes deterministically inside go-workflows and survives restarts seamlessly.
type Runner struct {
	db       *sql.DB
	backend  backend.Backend
	client   *client.Client
	worker   *worker.Worker
	store    core.Store
	vars     contract.ValueResolver
	secrets  contract.ValueResolver
	registry *pipeline.Registry
	gate     core.Gate

	workerCancel  context.CancelFunc
	workerStarted bool
}

// NewRunner opens (or creates) workflows.db and prepares the go-workflows client and worker.
// It also owns the internal `event_watches` table inside workflows.db for restart-safe wait_event routing.
func NewRunner(workflowsDBPath string, workerName string, st core.Store, vars, secrets contract.ValueResolver, registry *pipeline.Registry) (*Runner, error) {
	if workerName == "" {
		workerName = "botgate-main"
	}
	if workflowsDBPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(workflowsDBPath), 0o755); err != nil {
			return nil, fmt.Errorf("create workflows db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", workflowsDBPath)
	if err != nil {
		return nil, fmt.Errorf("open workflows sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS event_watches (
			run_id     TEXT PRIMARY KEY,
			event_name TEXT NOT NULL,
			match_key  TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_event_watches_lookup ON event_watches(event_name, match_key);
	`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init event_watches table: %w", err)
	}

	backendOpts := sqlite.WithBackendOptions(
		backend.WithWorkerName(workerName),
		backend.WithStickyTimeout(0),
	)
	b := sqlite.NewSqliteBackendWithDB(db, sqlite.WithApplyMigrations(true), backendOpts)

	c := client.New(b)
	opts := worker.DefaultOptions
	opts.SingleWorkerMode = true
	w := worker.New(b, &opts)

	rt := &Runner{
		db:       db,
		backend:  b,
		client:   c,
		worker:   w,
		store:    st,
		vars:     vars,
		secrets:  secrets,
		registry: registry,
	}

	if err := rt.registerAll(); err != nil {
		_ = b.Close()
		return nil, err
	}
	return rt, nil
}

// SetGate binds the Core Gate used by ctx.query and ctx.command inside async workflows.
func (r *Runner) SetGate(g core.Gate) {
	r.gate = g
}

// Start launches the durable workflow and activity worker.
func (r *Runner) Start(ctx context.Context) error {
	wCtx, cancel := context.WithCancel(ctx)
	r.workerCancel = cancel
	if err := r.worker.Start(wCtx); err != nil {
		cancel()
		return err
	}
	r.workerStarted = true
	return nil
}

// Close gracefully stops the worker and closes workflows.db.
// WaitForCompletion is only valid after a successful Start: an unstarted worker
// never launches its dispatcher, so waiting would block forever.
func (r *Runner) Close() error {
	if r.workerCancel != nil {
		r.workerCancel()
	}
	if r.workerStarted {
		_ = r.worker.WaitForCompletion()
		r.workerStarted = false
	}
	return r.backend.Close()
}

func (r *Runner) registerAll() error {
	if err := r.worker.RegisterWorkflow(r.runPipelineWorkflow); err != nil {
		return err
	}
	acts := []any{
		r.actLog,
		r.actGetVar,
		r.actRegisterEventWatch,
		r.actClearEventWatch,
		r.actUpdateRunStatus,
		r.actExecuteStep,
		r.actQueryPipeline,
		r.actCommandPipeline,
	}
	for _, a := range acts {
		if err := r.worker.RegisterActivity(a); err != nil {
			return err
		}
	}
	return nil
}

// --- core.WorkflowRunner & core.EventRouter ---

func (r *Runner) StartRun(ctx context.Context, req core.StartRunRequest) error {
	_, err := r.client.CreateWorkflowInstance(ctx, client.WorkflowInstanceOptions{
		InstanceID: req.RunID,
	}, r.runPipelineWorkflow, workflowInput{
		RunID:           req.RunID,
		PipelineName:    req.Pipeline.Name,
		Kind:            req.Pipeline.Kind,
		Mode:            req.Pipeline.Mode,
		FileName:        req.Pipeline.FileName,
		Script:          req.Pipeline.Script,
		Stages:          req.Pipeline.Stages,
		StartStage:      req.StartStage,
		Inputs:          req.Inputs,
		AdmittedActorID: req.AdmittedActorID,
		RunVars:         req.RunVars,
		RunSecrets:      req.RunSecrets,
		ParentActorID:   req.ParentActorID,
		Budget:          req.Budget,
	})
	return err
}

func (r *Runner) SignalRun(ctx context.Context, runID string, signalName string, payload any) error {
	return r.client.SignalWorkflow(ctx, runID, signalName, payload)
}

func (r *Runner) CancelRun(ctx context.Context, runID string, reason string) error {
	_ = r.deleteEventWatch(ctx, runID)
	_ = r.store.UpdateRunStatus(ctx, runID, core.RunCancelled, reason)
	return r.client.CancelWorkflowInstance(ctx, &workflow.Instance{InstanceID: runID})
}

func (r *Runner) MatchEvent(event core.Event) int {
	ctx := context.Background()
	runIDs, err := r.findRunsByEventWatch(ctx, event.Name, event.MatchKey)
	if err != nil {
		return 0
	}
	matched := 0
	for _, id := range runIDs {
		if err := r.client.SignalWorkflow(ctx, id, core.SignalEvent, event.Payload); err == nil {
			matched++
		}
	}
	return matched
}

func (r *Runner) registerEventWatch(ctx context.Context, runID, eventName, matchKey string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO event_watches (run_id, event_name, match_key, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET event_name = excluded.event_name, match_key = excluded.match_key
	`, runID, eventName, matchKey, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (r *Runner) deleteEventWatch(ctx context.Context, runID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM event_watches WHERE run_id = ?`, runID)
	return err
}

func (r *Runner) findRunsByEventWatch(ctx context.Context, eventName, matchKey string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT run_id FROM event_watches WHERE event_name = ? AND match_key = ?`, eventName, matchKey)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var runIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		runIDs = append(runIDs, id)
	}
	return runIDs, rows.Err()
}

// HasEventWatch reports whether a waiting run is registered for (eventName, matchKey).
func (r *Runner) HasEventWatch(ctx context.Context, eventName, matchKey string) bool {
	ids, err := r.findRunsByEventWatch(ctx, eventName, matchKey)
	return err == nil && len(ids) > 0
}

// --- Durable Starlark Workflow ---

type workflowInput struct {
	RunID           string                   `json:"run_id"`
	PipelineName    string                   `json:"pipeline_name"`
	Kind            core.PipelineKind        `json:"kind"`
	Mode            core.ExecutionMode       `json:"mode"`
	FileName        string                   `json:"file_name"`
	Script          string                   `json:"script"`
	Stages          []core.PipelineStage     `json:"stages,omitempty"`
	StartStage      int                      `json:"start_stage,omitempty"`
	Inputs          map[string]any           `json:"inputs"`
	AdmittedActorID string                   `json:"admitted_actor_id,omitempty"`
	RunVars         map[string]string        `json:"run_vars,omitempty"`
	RunSecrets      map[string]string        `json:"run_secrets,omitempty"`
	ParentActorID   string                   `json:"parent_actor_id,omitempty"`
	Budget          *core.CallBudgetSnapshot `json:"budget,omitempty"`
}

var singleAttemptOpts = workflow.ActivityOptions{
	RetryOptions: workflow.RetryOptions{
		MaxAttempts: 1,
	},
}

func (r *Runner) runPipelineWorkflow(ctx workflow.Context, in workflowInput) error {
	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: core.RunRunning,
	}).Get(ctx)

	pipe := &core.Pipeline{
		Name:     in.PipelineName,
		Kind:     in.Kind,
		Mode:     in.Mode,
		FileName: in.FileName,
		Script:   in.Script,
		Stages:   in.Stages,
	}
	runVars := make(map[string]string, len(in.RunVars))
	for k, v := range in.RunVars {
		runVars[k] = v
	}
	runSecrets := make(map[string]string, len(in.RunSecrets))
	for k, v := range in.RunSecrets {
		runSecrets[k] = v
	}
	bridge := &workflowBridge{
		rt:            r,
		wfCtx:         ctx,
		in:            in,
		budget:        core.CallBudgetFromSnapshot(in.Budget),
		admittedActor: strings.TrimSpace(in.AdmittedActorID),
		runVars:       runVars,
		runSecrets:    runSecrets,
		eventCh:       workflow.NewSignalChannel[map[string]any](ctx, core.SignalEvent),
	}

	endStage := len(in.Stages)
	if endStage == 0 {
		endStage = 2
	}
	_, err := pipeline.RunStarlarkStages(pipe, in.Inputs, bridge, in.StartStage, endStage)
	if err != nil {
		_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
			RunID: in.RunID, Status: core.RunFailed, ErrMsg: err.Error(),
		}).Get(ctx)
		return err
	}

	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: core.RunCompleted,
	}).Get(ctx)
	return nil
}

// workflowBridge implements pipeline.HostBridge backed by deterministic go-workflows Activities,
// Timers, and Signals.
type workflowBridge struct {
	rt            *Runner
	wfCtx         workflow.Context
	in            workflowInput
	budget        *core.CallBudget
	admittedActor string
	runVars       map[string]string
	runSecrets    map[string]string
	eventCh       workflow.Channel[map[string]any]
	stage         string
}

func (b *workflowBridge) UseStage(name string) { b.stage = name }

func (b *workflowBridge) deriveBudget() (*core.CallBudgetSnapshot, error) {
	if b.budget == nil {
		return nil, nil
	}
	child, err := b.budget.Derive()
	if err != nil {
		return nil, err
	}
	return child.Snapshot(), nil
}

func (b *workflowBridge) RunID() string        { return b.in.RunID }
func (b *workflowBridge) PipelineName() string { return b.in.PipelineName }
func (b *workflowBridge) StageName() string    { return b.stage }
func (b *workflowBridge) PipelineKind() core.PipelineKind {
	if b.in.Kind != "" {
		return b.in.Kind
	}
	return core.KindCommand
}
func (b *workflowBridge) ExecutionMode() core.ExecutionMode {
	if b.in.Mode != "" {
		return b.in.Mode
	}
	return core.ModeAsync
}

func (b *workflowBridge) Log(msg string) error {
	_, err := workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actLog, logIn{
		PipelineName: b.in.PipelineName,
		RunID:        b.in.RunID,
		Message:      msg,
	}).Get(b.wfCtx)
	return err
}

func (b *workflowBridge) GetVar(namespace, key string) (string, error) {
	if namespace == pipeline.SysNamespace {
		return core.LookupSys(core.SysValues(b.in.RunID, b.in.PipelineName, b.StageName(), b.admittedActor), key)
	}
	if namespace == pipeline.RunNamespace {
		val, ok := b.runVars[key]
		if !ok {
			return "", fmt.Errorf("runner %q not set", key)
		}
		return val, nil
	}
	return workflow.ExecuteActivity[string](b.wfCtx, singleAttemptOpts, b.rt.actGetVar, getVarIn{
		Namespace: namespace,
		Key:       key,
	}).Get(b.wfCtx)
}

func (b *workflowBridge) SetRunnerVar(key, value string) error {
	if pipeline.IsReservedRunnerVarKey(key) {
		return fmt.Errorf("ctx.set_var: key %q is reserved", key)
	}
	b.runVars[key] = value
	return nil
}

func (b *workflowBridge) CallBinding(stepType string, args map[string]any, kind core.PipelineKind, mode core.ExecutionMode) (map[string]any, error) {
	childBudget, err := b.deriveBudget()
	if err != nil {
		return nil, err
	}
	res, err := workflow.ExecuteActivity[execStepOut](b.wfCtx, singleAttemptOpts, b.rt.actExecuteStep, execStepIn{
		RunID:         b.in.RunID,
		PipelineName:  b.in.PipelineName,
		Kind:          kind,
		Mode:          mode,
		Inputs:        b.in.Inputs,
		Budget:        childBudget,
		RunVars:       copyStringMap(b.runVars),
		RunSecrets:    copyStringMap(b.runSecrets),
		ParentActorID: b.in.ParentActorID,
		Stage:         b.stage,
		Step: core.StepSpec{
			ID:     stepType,
			Type:   stepType,
			Config: args,
		},
	}).Get(b.wfCtx)
	if err != nil {
		return nil, err
	}
	if res.AdmittedActorID != "" {
		b.admittedActor = res.AdmittedActorID
	}
	for k, v := range res.RunVarsDelta {
		b.runVars[k] = v
	}
	for k, v := range res.RunSecretsDelta {
		b.runSecrets[k] = v
	}
	return res.Output, nil
}

func (b *workflowBridge) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	childBudget, err := b.deriveBudget()
	if err != nil {
		return nil, err
	}
	if secrets == nil {
		secrets = copyStringMap(b.runSecrets)
	}
	return workflow.ExecuteActivity[map[string]any](b.wfCtx, singleAttemptOpts, b.rt.actQueryPipeline, subPipelineIn{
		RunID:         b.in.RunID,
		PipelineName:  pipelineName,
		Inputs:        inputs,
		Secrets:       secrets,
		ParentActorID: b.in.ParentActorID,
		Budget:        childBudget,
	}).Get(b.wfCtx)
}

func (b *workflowBridge) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if b.PipelineKind() != core.KindCommand {
		return nil, fmt.Errorf("ctx.command is only available in command pipelines")
	}
	childBudget, err := b.deriveBudget()
	if err != nil {
		return nil, err
	}
	if secrets == nil {
		secrets = copyStringMap(b.runSecrets)
	}
	return workflow.ExecuteActivity[map[string]any](b.wfCtx, singleAttemptOpts, b.rt.actCommandPipeline, subPipelineIn{
		RunID:         b.in.RunID,
		PipelineName:  pipelineName,
		Inputs:        inputs,
		Secrets:       secrets,
		ParentActorID: b.in.ParentActorID,
		Budget:        childBudget,
	}).Get(b.wfCtx)
}

func (b *workflowBridge) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := b.runSecrets[k]; ok {
			out[k] = v
		}
	}
	return out
}

func (b *workflowBridge) Sleep(d time.Duration) error {
	_, _ = workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actUpdateRunStatus, updateRunStatusIn{
		RunID: b.in.RunID, Status: core.RunWaiting,
	}).Get(b.wfCtx)

	_, err := workflow.ScheduleTimer(b.wfCtx, d).Get(b.wfCtx)

	_, _ = workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actUpdateRunStatus, updateRunStatusIn{
		RunID: b.in.RunID, Status: core.RunRunning,
	}).Get(b.wfCtx)
	return err
}

func (b *workflowBridge) WaitEvent(eventName, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
	if _, err := workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actRegisterEventWatch, registerEventWatchIn{
		RunID:     b.in.RunID,
		EventName: eventName,
		MatchKey:  matchKey,
	}).Get(b.wfCtx); err != nil {
		return nil, false, err
	}

	var (
		timedOut bool
		payload  map[string]any
	)
	if timeout > 0 {
		tCtx, cancelTimer := workflow.WithCancel(b.wfCtx)
		tFuture := workflow.ScheduleTimer(tCtx, timeout)
		workflow.Select(b.wfCtx,
			workflow.Await(tFuture, func(_ workflow.Context, _ workflow.Future[any]) {
				timedOut = true
			}),
			workflow.Receive(b.eventCh, func(_ workflow.Context, p map[string]any, _ bool) {
				cancelTimer()
				payload = p
			}),
		)
	} else {
		p, _ := b.eventCh.Receive(b.wfCtx)
		payload = p
	}

	_, _ = workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actClearEventWatch, b.in.RunID).Get(b.wfCtx)
	_, _ = workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actUpdateRunStatus, updateRunStatusIn{
		RunID: b.in.RunID, Status: core.RunRunning,
	}).Get(b.wfCtx)

	return payload, timedOut, nil
}

func (b *workflowBridge) ListBindingTypes(kind core.PipelineKind, mode core.ExecutionMode) []string {
	if b.rt.registry == nil {
		return nil
	}
	return b.rt.registry.AllowedTypes(kind, mode)
}

// --- Deterministic Activities ---

type logIn struct {
	PipelineName string `json:"pipeline_name"`
	RunID        string `json:"run_id"`
	Message      string `json:"message"`
}

func (r *Runner) actLog(_ context.Context, in logIn) (bool, error) {
	log.Printf("[pipeline:%s run:%s] %s", in.PipelineName, in.RunID, in.Message)
	return true, nil
}

type getVarIn struct {
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
}

func (r *Runner) actGetVar(ctx context.Context, in getVarIn) (string, error) {
	if r.vars == nil {
		return "", fmt.Errorf("var provider not configured")
	}
	return r.vars.Get(ctx, in.Namespace, in.Key)
}

type registerEventWatchIn struct {
	RunID     string `json:"run_id"`
	EventName string `json:"event_name"`
	MatchKey  string `json:"match_key"`
}

func (r *Runner) actRegisterEventWatch(ctx context.Context, in registerEventWatchIn) (bool, error) {
	if err := r.registerEventWatch(ctx, in.RunID, in.EventName, in.MatchKey); err != nil {
		return false, err
	}
	_ = r.store.UpdateRunStatus(ctx, in.RunID, core.RunWaiting, "")
	return true, nil
}

func (r *Runner) actClearEventWatch(ctx context.Context, runID string) (bool, error) {
	return true, r.deleteEventWatch(ctx, runID)
}

type updateRunStatusIn struct {
	RunID  string            `json:"run_id"`
	Status core.RunStatus `json:"status"`
	ErrMsg string            `json:"err_msg"`
}

func (r *Runner) actUpdateRunStatus(ctx context.Context, in updateRunStatusIn) (bool, error) {
	return true, r.store.UpdateRunStatus(ctx, in.RunID, in.Status, in.ErrMsg)
}

type execStepIn struct {
	RunID        string                      `json:"run_id"`
	PipelineName string                      `json:"pipeline_name"`
	Kind         core.PipelineKind        `json:"kind"`
	Mode         core.ExecutionMode       `json:"mode"`
	Inputs       map[string]any              `json:"inputs"`
	Budget       *core.CallBudgetSnapshot `json:"budget,omitempty"`
	RunVars       map[string]string        `json:"run_vars,omitempty"`
	RunSecrets    map[string]string        `json:"run_secrets,omitempty"`
	ParentActorID string                   `json:"parent_actor_id,omitempty"`
	Stage         string                   `json:"stage,omitempty"`
	Step          core.StepSpec            `json:"step"`
}

type execStepOut struct {
	Output          map[string]any    `json:"output,omitempty"`
	AdmittedActorID string            `json:"admitted_actor_id,omitempty"`
	RunVarsDelta    map[string]string `json:"run_vars_delta,omitempty"`
	RunSecretsDelta map[string]string `json:"run_secrets_delta,omitempty"`
}

func (r *Runner) persistedRunActorID(ctx context.Context, runID string) (string, error) {
	if r.store == nil || strings.TrimSpace(runID) == "" {
		return "", nil
	}
	run, err := r.store.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if run == nil {
		return "", nil
	}
	return strings.TrimSpace(run.ActorID), nil
}

func (r *Runner) actExecuteStep(ctx context.Context, in execStepIn) (execStepOut, error) {
	if in.Budget != nil {
		ctx = core.WithCallBudget(ctx, core.CallBudgetFromSnapshot(in.Budget))
	}
	kind := in.Kind
	if kind == "" {
		kind = core.KindCommand
	}
	mode := in.Mode
	if mode == "" {
		mode = core.ModeAsync
	}
	exec, err := r.registry.GetAllowed(in.Step.Type, kind, mode)
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}

	runVars := pipeline.NewRunScopedResolver(r.vars, in.RunVars)
	runSecrets := pipeline.NewRunScopedResolver(r.secrets, in.RunSecrets)
	var varsDelta, secretsDelta map[string]string
	actorID, err := r.persistedRunActorID(ctx, in.RunID)
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s load actor failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}
	admittedActor := actorID
	sys := core.SysValues(in.RunID, in.PipelineName, in.Stage, actorID)
	state := &contract.StepState{
		Run:             &contract.RunMeta{ID: in.RunID, PipelineName: in.PipelineName, ActorID: actorID, Inputs: in.Inputs},
		AdmittedActorID: actorID,
		ParentActorID:   in.ParentActorID,
		Inputs:          in.Inputs,
		Vars:            core.AttachSys(runVars, sys),
		Secrets:         runSecrets,
		SetRunVar: func(k, v string) {
			runVars.Set(k, v)
			if varsDelta == nil {
				varsDelta = map[string]string{}
			}
			varsDelta[k] = v
		},
		SetRunSecret: func(k, v string) {
			runSecrets.Set(k, v)
			if secretsDelta == nil {
				secretsDelta = map[string]string{}
			}
			secretsDelta[k] = v
		},
		SetAdmittedActor: func(id string) {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				return
			}
			admittedActor = trimmed
		},
	}
	out, err := exec.Execute(ctx, in.Step, core.ScopeStepState(state, exec, in.Step, sys))
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}
	if admittedActor != "" && admittedActor != actorID && r.store != nil {
		if err := r.store.UpdateRunActorID(ctx, in.RunID, admittedActor); err != nil {
			log.Printf("[workflow] run=%s pipeline=%s step=%s persist actor failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
			return execStepOut{}, err
		}
	}
	return execStepOut{
		Output:          out,
		AdmittedActorID: admittedActor,
		RunVarsDelta:    varsDelta,
		RunSecretsDelta: secretsDelta,
	}, nil
}

func copyStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

type subPipelineIn struct {
	RunID         string                   `json:"run_id,omitempty"`
	PipelineName  string                   `json:"pipeline_name"`
	Inputs        map[string]any           `json:"inputs"`
	Secrets       map[string]string        `json:"secrets,omitempty"`
	ParentActorID string                   `json:"parent_actor_id,omitempty"`
	Budget        *core.CallBudgetSnapshot `json:"budget,omitempty"`
}

func (r *Runner) subPipelineParentActorID(ctx context.Context, in subPipelineIn) (string, error) {
	actor, err := r.persistedRunActorID(ctx, in.RunID)
	if err != nil {
		return "", err
	}
	if actor != "" {
		return actor, nil
	}
	return strings.TrimSpace(in.ParentActorID), nil
}

func (r *Runner) actQueryPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	if r.gate == nil {
		return nil, fmt.Errorf("ctx.query: gate not configured")
	}
	if in.Budget != nil {
		ctx = core.WithCallBudget(ctx, core.CallBudgetFromSnapshot(in.Budget))
	}
	parentActor, err := r.subPipelineParentActorID(ctx, in)
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s ctx.query load actor failed: %v", in.RunID, in.PipelineName, err)
		return nil, err
	}
	if parentActor != "" {
		ctx = core.WithParentActorID(ctx, parentActor)
	}
	res, err := r.gate.Query(ctx, core.ExecuteRequest{
		PipelineName: in.PipelineName,
		Inputs:       in.Inputs,
		Secrets:      in.Secrets,
	})
	if err != nil {
		return nil, err
	}
	if res == nil || res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

func (r *Runner) actCommandPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	if r.gate == nil {
		return nil, fmt.Errorf("ctx.command: gate not configured")
	}
	if in.Budget != nil {
		ctx = core.WithCallBudget(ctx, core.CallBudgetFromSnapshot(in.Budget))
	}
	parentActor, err := r.subPipelineParentActorID(ctx, in)
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s ctx.command load actor failed: %v", in.RunID, in.PipelineName, err)
		return nil, err
	}
	if parentActor != "" {
		ctx = core.WithParentActorID(ctx, parentActor)
	}
	res, err := r.gate.Command(ctx, core.ExecuteRequest{
		PipelineName: in.PipelineName,
		Inputs:       in.Inputs,
		Secrets:      in.Secrets,
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"run_id": res.RunID,
		"status": string(res.Status),
	}
	if res.Output != nil {
		out["output"] = res.Output
	}
	return out, nil
}
