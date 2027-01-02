package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/cschleiden/go-workflows/backend"
	"github.com/cschleiden/go-workflows/backend/sqlite"
	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/worker"
	"github.com/cschleiden/go-workflows/workflow"
	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/contract"
)

// SignalEvent 是工作流等待外部事件时使用的信号名称。
const SignalEvent = "event.received"

// Event 表示路由给等待中工作流的外部事件或系统信号。
type Event struct {
	Name     string         `json:"name"`
	MatchKey string         `json:"match_key"`
	Payload  map[string]any `json:"payload,omitempty"`
}

// StartRunRequest 携带启动持久化异步工作流所需的输入、变量、密钥与调用预算。
type StartRunRequest struct {
	RunID      string
	Pipeline   *commonpipeline.Pipeline
	Inputs     map[string]any
	RunVars    map[string]string
	RunSecrets map[string]string
	Budget     *callctx.Snapshot
	CallChain  []contract.CallFrame
	StartStage int
}

// Runner is the durable commonpipeline.WorkflowRunner implementation backed by
// cschleiden/go-workflows and a dedicated SQLite database (workflows.db).
// Every async Starlark workflow executes deterministically inside go-workflows and survives restarts seamlessly.
// RunnerDeps 汇总构造 Runner 所需的外部依赖与契约接口。
type RunnerDeps struct {
	WorkflowsDBPath string
	WorkerName      string
	Store           commonstore.RunStore
	Vars            contract.ValueResolver
	Secrets         contract.ValueResolver
	Scripts         script.Engine
	Registry        script.StepRegistry
}

type Runner struct {
	db       *sql.DB
	backend  backend.Backend
	client   *client.Client
	worker   *worker.Worker
	store    commonstore.RunStore
	vars     contract.ValueResolver
	secrets  contract.ValueResolver
	scripts  script.Engine
	registry script.StepRegistry
	gate     commonpipeline.Gate

	workerCancel  context.CancelFunc
	workerStarted bool
}

// NewRunner 打开（或创建）workflows.db 并初始化 go-workflows 客户端与 Worker，
// 同时维护用于重启安全 wait_event 路由的 event_watches 表。
func NewRunner(deps RunnerDeps) (*Runner, error) {
	if deps.Scripts == nil {
		return nil, fmt.Errorf("workflow script engine is required")
	}
	workerName := deps.WorkerName
	if workerName == "" {
		workerName = "botgate-main"
	}
	if deps.WorkflowsDBPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(deps.WorkflowsDBPath), 0o755); err != nil {
			return nil, fmt.Errorf("create workflows db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", deps.WorkflowsDBPath)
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
		store:    deps.Store,
		vars:     deps.Vars,
		secrets:  deps.Secrets,
		scripts:  deps.Scripts,
		registry: deps.Registry,
	}

	if err := rt.registerAll(); err != nil {
		_ = b.Close()
		return nil, err
	}
	return rt, nil
}

// SetGate binds the Core Gate used by ctx.query and ctx.command inside async workflows.
func (r *Runner) SetGate(g commonpipeline.Gate) {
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

// --- commonpipeline.WorkflowRunner & EventRouter ---

func (r *Runner) StartRun(ctx context.Context, req StartRunRequest) error {
	_, err := r.client.CreateWorkflowInstance(ctx, client.WorkflowInstanceOptions{
		InstanceID: req.RunID,
	}, r.runPipelineWorkflow, workflowInput{
		RunID:        req.RunID,
		PipelineName: req.Pipeline.Name,
		Kind:         req.Pipeline.Kind,
		Mode:         req.Pipeline.Mode,
		FileName:     req.Pipeline.FileName,
		Script:       req.Pipeline.Script,
		Stages:       req.Pipeline.Stages,
		StartStage:   req.StartStage,
		Inputs:       exactJSONMap(req.Inputs),
		RunVars:      req.RunVars,
		RunSecrets:   req.RunSecrets,
		Budget:       req.Budget,
		CallChain:    req.CallChain,
	})
	return err
}

func (r *Runner) SignalRun(ctx context.Context, runID string, signalName string, payload any) error {
	return r.client.SignalWorkflow(ctx, runID, signalName, payload)
}

func (r *Runner) CancelRun(ctx context.Context, runID string, reason string) error {
	_ = r.deleteEventWatch(ctx, runID)
	_ = r.store.UpdateRunStatus(ctx, runID, commonpipeline.RunCancelled, reason)
	return r.client.CancelWorkflowInstance(ctx, &workflow.Instance{InstanceID: runID})
}

func (r *Runner) MatchEvent(event Event) int {
	ctx := context.Background()
	runIDs, err := r.findRunsByEventWatch(ctx, event.Name, event.MatchKey)
	if err != nil {
		return 0
	}
	matched := 0
	for _, id := range runIDs {
		if err := r.client.SignalWorkflow(ctx, id, SignalEvent, event.Payload); err == nil {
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

type exactJSONMap map[string]any

func (m *exactJSONMap) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return err
	}
	*m = out
	return nil
}

type workflowInput struct {
	RunID        string                   `json:"run_id"`
	PipelineName string                   `json:"pipeline_name"`
	Kind         commonpipeline.PipelineKind        `json:"kind"`
	Mode         commonpipeline.ExecutionMode       `json:"mode"`
	FileName     string                   `json:"file_name"`
	Script       string                   `json:"script"`
	Stages       []commonpipeline.PipelineStage     `json:"stages,omitempty"`
	StartStage   int                      `json:"start_stage,omitempty"`
	Inputs       exactJSONMap             `json:"inputs"`
	RunVars      map[string]string        `json:"run_vars,omitempty"`
	RunSecrets   map[string]string        `json:"run_secrets,omitempty"`
	Budget       *callctx.Snapshot `json:"budget,omitempty"`
	CallChain    []contract.CallFrame     `json:"call_chain,omitempty"`
}

var singleAttemptOpts = workflow.ActivityOptions{
	RetryOptions: workflow.RetryOptions{
		MaxAttempts: 1,
	},
}

func (r *Runner) runPipelineWorkflow(ctx workflow.Context, in workflowInput) error {
	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: commonpipeline.RunRunning,
	}).Get(ctx)

	pipe := &commonpipeline.Pipeline{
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
		rt:         r,
		wfCtx:      ctx,
		in:         in,
		budget:     callctx.FromSnapshot(in.Budget),
		runVars:    runVars,
		runSecrets: runSecrets,
		eventCh:    workflow.NewSignalChannel[map[string]any](ctx, SignalEvent),
	}

	endStage := len(in.Stages)
	if endStage == 0 {
		endStage = 2
	}
	_, err := r.scripts.RunStages(pipe, map[string]any(in.Inputs), bridge, in.StartStage, endStage)
	if err != nil {
		_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
			RunID: in.RunID, Status: commonpipeline.RunFailed, ErrMsg: err.Error(),
		}).Get(ctx)
		return err
	}

	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: commonpipeline.RunCompleted,
	}).Get(ctx)
	return nil
}

// workflowBridge implements pipeline.HostBridge backed by deterministic go-workflows Activities,
// Timers, and Signals.
type workflowBridge struct {
	rt         *Runner
	wfCtx      workflow.Context
	in         workflowInput
	budget     *callctx.Budget
	runVars    map[string]string
	runSecrets map[string]string
	eventCh    workflow.Channel[map[string]any]
	stage      string
}

func (b *workflowBridge) UseStage(name string) { b.stage = name }

func (b *workflowBridge) deriveBudget() (*callctx.Snapshot, error) {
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
func (b *workflowBridge) PipelineKind() commonpipeline.PipelineKind {
	if b.in.Kind != "" {
		return b.in.Kind
	}
	return commonpipeline.KindCommand
}
func (b *workflowBridge) ExecutionMode() commonpipeline.ExecutionMode {
	if b.in.Mode != "" {
		return b.in.Mode
	}
	return commonpipeline.ModeAsync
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
	if namespace == value.SysNamespace {
		return value.LookupSys(value.SysValues(b.in.RunID, b.in.PipelineName, b.StageName(), b.runVars["actor_id"]), key)
	}
	if namespace == value.RunNamespace {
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
	b.runVars[key] = value
	return nil
}

func (b *workflowBridge) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	childBudget, err := b.deriveBudget()
	if err != nil {
		return nil, err
	}
	res, err := workflow.ExecuteActivity[execStepOut](b.wfCtx, singleAttemptOpts, b.rt.actExecuteStep, execStepIn{
		RunID:        b.in.RunID,
		PipelineName: b.in.PipelineName,
		Kind:         kind,
		Mode:         mode,
		Inputs:       b.in.Inputs,
		Budget:       childBudget,
		CallChain:    b.in.CallChain,
		RunVars:      copyStringMap(b.runVars),
		RunSecrets:   copyStringMap(b.runSecrets),
		Stage:        b.stage,
		Step: contract.StepSpec{
			ID:     stepType,
			Type:   stepType,
			Config: args,
		},
	}).Get(b.wfCtx)
	if err != nil {
		return nil, err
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
	return workflow.ExecuteActivity[map[string]any](b.wfCtx, singleAttemptOpts, b.rt.actQueryPipeline, subPipelineIn{
		PipelineName: pipelineName,
		Inputs:       exactJSONMap(inputs),
		Secrets:      secrets,
		Budget:       childBudget,
		CallChain:    contract.AppendCallFrame(b.in.CallChain, b.in.PipelineName, map[string]any(b.in.Inputs)),
	}).Get(b.wfCtx)
}

func (b *workflowBridge) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if b.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is only available in command pipelines")
	}
	childBudget, err := b.deriveBudget()
	if err != nil {
		return nil, err
	}
	return workflow.ExecuteActivity[map[string]any](b.wfCtx, singleAttemptOpts, b.rt.actCommandPipeline, subPipelineIn{
		PipelineName: pipelineName,
		Inputs:       exactJSONMap(inputs),
		Secrets:      secrets,
		Budget:       childBudget,
		CallChain:    contract.AppendCallFrame(b.in.CallChain, b.in.PipelineName, map[string]any(b.in.Inputs)),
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
		RunID: b.in.RunID, Status: commonpipeline.RunWaiting,
	}).Get(b.wfCtx)

	_, err := workflow.ScheduleTimer(b.wfCtx, d).Get(b.wfCtx)

	_, _ = workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actUpdateRunStatus, updateRunStatusIn{
		RunID: b.in.RunID, Status: commonpipeline.RunRunning,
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
		RunID: b.in.RunID, Status: commonpipeline.RunRunning,
	}).Get(b.wfCtx)

	return payload, timedOut, nil
}

func (b *workflowBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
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
	_ = r.store.UpdateRunStatus(ctx, in.RunID, commonpipeline.RunWaiting, "")
	return true, nil
}

func (r *Runner) actClearEventWatch(ctx context.Context, runID string) (bool, error) {
	return true, r.deleteEventWatch(ctx, runID)
}

type updateRunStatusIn struct {
	RunID  string         `json:"run_id"`
	Status commonpipeline.RunStatus `json:"status"`
	ErrMsg string         `json:"err_msg"`
}

func (r *Runner) actUpdateRunStatus(ctx context.Context, in updateRunStatusIn) (bool, error) {
	return true, r.store.UpdateRunStatus(ctx, in.RunID, in.Status, in.ErrMsg)
}

type execStepIn struct {
	RunID        string                   `json:"run_id"`
	PipelineName string                   `json:"pipeline_name"`
	Kind         commonpipeline.PipelineKind        `json:"kind"`
	Mode         commonpipeline.ExecutionMode       `json:"mode"`
	Inputs       exactJSONMap             `json:"inputs"`
	Budget       *callctx.Snapshot `json:"budget,omitempty"`
	CallChain    []contract.CallFrame     `json:"call_chain,omitempty"`
	RunVars      map[string]string        `json:"run_vars,omitempty"`
	RunSecrets   map[string]string        `json:"run_secrets,omitempty"`
	Stage        string                   `json:"stage,omitempty"`
	Step         contract.StepSpec            `json:"step"`
}

type execStepOut struct {
	Output          map[string]any    `json:"output,omitempty"`
	RunVarsDelta    map[string]string `json:"run_vars_delta,omitempty"`
	RunSecretsDelta map[string]string `json:"run_secrets_delta,omitempty"`
}

func (r *Runner) actExecuteStep(ctx context.Context, in execStepIn) (execStepOut, error) {
	if in.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(in.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, in.CallChain)
	kind := in.Kind
	if kind == "" {
		kind = commonpipeline.KindCommand
	}
	mode := in.Mode
	if mode == "" {
		mode = commonpipeline.ModeAsync
	}
	exec, err := r.registry.GetAllowed(in.Step.Type, kind, mode)
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}

	runVars := value.NewRunScoped(r.vars, in.RunVars)
	runSecrets := value.NewRunScoped(r.secrets, in.RunSecrets)
	var varsDelta, secretsDelta map[string]string
	actorID := in.RunVars["actor_id"]
	sys := value.SysValues(in.RunID, in.PipelineName, in.Stage, actorID)
	state := &contract.StepState{
		Run:     &contract.RunMeta{ID: in.RunID, PipelineName: in.PipelineName, ActorID: actorID, Inputs: map[string]any(in.Inputs)},
		Inputs:  map[string]any(in.Inputs),
		Vars:    value.AttachSys(runVars, sys),
		Secrets: runSecrets,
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
	}
	out, err := exec.Execute(ctx, in.Step, value.ScopeStepState(state, exec, in.Step, sys))
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}
	return execStepOut{
		Output:          out,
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
	PipelineName string                   `json:"pipeline_name"`
	Inputs       exactJSONMap             `json:"inputs"`
	Secrets      map[string]string        `json:"secrets,omitempty"`
	Budget       *callctx.Snapshot `json:"budget,omitempty"`
	CallChain    []contract.CallFrame     `json:"call_chain,omitempty"`
}

func (r *Runner) actQueryPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	if r.gate == nil {
		return nil, fmt.Errorf("ctx.query: gate not configured")
	}
	if in.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(in.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, in.CallChain)
	res, err := r.gate.Query(ctx, commonpipeline.ExecuteRequest{
		PipelineName: in.PipelineName,
		Inputs:       map[string]any(in.Inputs),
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
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(in.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, in.CallChain)
	res, err := r.gate.Command(ctx, commonpipeline.ExecuteRequest{
		PipelineName: in.PipelineName,
		Inputs:       map[string]any(in.Inputs),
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
