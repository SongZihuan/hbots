package core

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Signal names exchanged between Core/Steps and Runtime.
const (
	SignalEvent = "event.received"
)

// IDGenerator creates unique IDs for runs and messages.
type IDGenerator func() string

// Engine is the pure, passive Command/Query core of BotGate implementing gate.Gate.
// It has ZERO concept of users, roles, or authentication — all authorization lives
// in pipeline guard_* stages and pluggable Bindings (e.g. plugins/auth).
type Engine struct {
	store      Store
	pipelines  PipelineRepository
	runtime    WorkflowRunner
	scripts    ScriptRunner
	vars       plugin.ValueResolver
	secrets    plugin.ValueResolver
	mu         sync.RWMutex
	executors  map[string]plugin.StepExecutor
	newID      IDGenerator
	callLimits gate.CallLimits
}

// EngineDeps groups the driven ports injected into Engine.
type EngineDeps struct {
	Store      Store
	Pipelines  PipelineRepository
	Workflow   WorkflowRunner
	Scripts    ScriptRunner
	Vars       plugin.ValueResolver
	Secrets    plugin.ValueResolver
	Executors  []plugin.StepExecutor
	NewID      IDGenerator
	CallLimits gate.CallLimits
}

var _ gate.Gate = (*Engine)(nil)

// NewEngine constructs a passive Core Engine from its ports.
func NewEngine(deps EngineDeps) *Engine {
	execMap := make(map[string]plugin.StepExecutor, len(deps.Executors))
	for _, ex := range deps.Executors {
		execMap[ex.Type()] = ex
	}
	idGen := deps.NewID
	if idGen == nil {
		idGen = func() string {
			return fmt.Sprintf("%d", time.Now().UnixNano())
		}
	}
	return &Engine{
		store:      deps.Store,
		pipelines:  deps.Pipelines,
		runtime:    deps.Workflow,
		scripts:    deps.Scripts,
		vars:       deps.Vars,
		secrets:    deps.Secrets,
		executors:  execMap,
		newID:      idGen,
		callLimits: deps.CallLimits.Normalize(),
	}
}

func (e *Engine) prepareCallContext(ctx context.Context, pipe *gate.Pipeline) context.Context {
	budget := CallBudgetFromContext(ctx)
	if budget == nil {
		budget = NewCallBudget(e.callLimits)
	}
	budget = budget.Tighten(pipe.MaxDepth, pipe.MaxCalls)
	return WithCallBudget(ctx, budget)
}

// RegisterStep registers a Binding's StepExecutor for inline sync execution.
func (e *Engine) RegisterStep(exec plugin.StepExecutor) {
	e.mu.Lock()
	e.executors[exec.Type()] = exec
	e.mu.Unlock()
}

// Command executes a state-mutating pipeline (sync fast-path or durable async).
func (e *Engine) Command(ctx context.Context, req gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	pipe, err := e.resolvePipeline(ctx, req.PipelineName, gate.KindCommand)
	if err != nil {
		return nil, err
	}
	ctx = e.prepareCallContext(ctx, pipe)

	// For async Starlark pipelines, run the leading guard_* stage synchronously
	// before creating a Run or returning 202 Accepted (fail-fast pre-flight check).
	var (
		startStage int
		runVars    map[string]string
		runSecrets = copySecrets(req.Secrets)
	)
	if pipe.ShouldRunAsync() && pipe.Script != "" && e.scripts != nil {
		preState := &plugin.StepState{
			Inputs:  req.Inputs,
			Vars:    AttachSys(e.vars, SysValues("", pipe.Name, "", "")),
			Secrets: e.secrets,
		}
		preRes, err := e.scripts.RunPreFlightGuards(ctx, pipe, preState, req.Secrets)
		if err != nil {
			return nil, err
		}
		startStage = preRes.NextStage
		runVars = preRes.RunVars
		runSecrets = preRes.RunSecrets
	}

	now := time.Now().UTC()
	run := &gate.Run{
		ID:           e.newID(),
		PipelineName: pipe.Name,
		ActorID:      runVars["actor_id"],
		Inputs:       req.Inputs,
		Status:       gate.RunPending,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := e.store.CreateRun(ctx, run); err != nil {
		return nil, err
	}

	if !pipe.ShouldRunAsync() {
		return e.executeSyncCommand(ctx, pipe, run, req.Secrets)
	}

	if err := e.runtime.StartRun(ctx, StartRunRequest{
		RunID:      run.ID,
		Pipeline:   pipe,
		Inputs:     req.Inputs,
		RunVars:    runVars,
		RunSecrets: runSecrets,
		Budget:     CallBudgetFromContext(ctx).Snapshot(),
		StartStage: startStage,
	}); err != nil {
		_ = e.store.UpdateRunStatus(ctx, run.ID, gate.RunFailed, err.Error())
		return nil, err
	}

	return &gate.ExecuteResult{
		RunID:  run.ID,
		Status: gate.RunPending,
	}, nil
}

// Query executes a read-only pipeline synchronously with zero Run persistence overhead.
func (e *Engine) Query(ctx context.Context, req gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	pipe, err := e.resolvePipeline(ctx, req.PipelineName, gate.KindQuery)
	if err != nil {
		return nil, err
	}
	ctx = e.prepareCallContext(ctx, pipe)

	state := &plugin.StepState{
		Inputs:  req.Inputs,
		StepOut: make(map[string]map[string]any, len(pipe.Steps)),
		Vars:    AttachSys(e.vars, SysValues("", pipe.Name, "", "")),
		Secrets: e.secrets,
	}
	out, err := e.runInline(ctx, pipe, state, req.Secrets)
	if err != nil {
		return nil, err
	}

	return &gate.ExecuteResult{
		Status: gate.RunCompleted,
		Output: out,
	}, nil
}

func (e *Engine) resolvePipeline(ctx context.Context, name string, expectedKind gate.PipelineKind) (*gate.Pipeline, error) {
	pipe, err := e.pipelines.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := pipe.Validate(); err != nil {
		return nil, fmt.Errorf("%w: pipeline %q: %v", gate.ErrInvalidKind, pipe.Name, err)
	}
	if pipe.EffectiveKind() != expectedKind {
		return nil, fmt.Errorf("%w: pipeline %q is a %s, cannot invoke as %s",
			gate.ErrInvalidKind, pipe.Name, pipe.EffectiveKind(), expectedKind)
	}
	return pipe, nil
}

func (e *Engine) executeSyncCommand(ctx context.Context, pipe *gate.Pipeline, run *gate.Run, secrets map[string]string) (*gate.ExecuteResult, error) {
	if err := e.store.UpdateRunStatus(ctx, run.ID, gate.RunRunning, ""); err != nil {
		return nil, err
	}

	state := &plugin.StepState{
		Run:     run,
		Inputs:  run.Inputs,
		StepOut: make(map[string]map[string]any, len(pipe.Steps)),
		Vars:    AttachSys(e.vars, SysValues(run.ID, pipe.Name, "", run.ActorID)),
		Secrets: e.secrets,
	}

	out, err := e.runInline(ctx, pipe, state, secrets)
	if err != nil {
		_ = e.store.UpdateRunStatus(ctx, run.ID, gate.RunFailed, err.Error())
		return nil, err
	}

	if err := e.store.UpdateRunStatus(ctx, run.ID, gate.RunCompleted, ""); err != nil {
		return nil, err
	}

	return &gate.ExecuteResult{
		RunID:  run.ID,
		Status: gate.RunCompleted,
		Output: out,
	}, nil
}

func (e *Engine) runInline(ctx context.Context, pipe *gate.Pipeline, state *plugin.StepState, secrets map[string]string) (map[string]any, error) {
	if pipe.Script != "" {
		if e.scripts == nil {
			return nil, fmt.Errorf("starlark script runner not configured")
		}
		return e.scripts.RunSync(ctx, pipe, state, secrets)
	}

	// Built-in step-based pipelines also receive inbound Secrets under the "runner" namespace.
	if len(secrets) > 0 {
		state.Secrets = &inlineSecretResolver{local: secrets, fallback: state.Secrets}
	}

	var lastOut map[string]any
	for _, step := range pipe.Steps {
		e.mu.RLock()
		exec, ok := e.executors[step.Type]
		e.mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("unknown step type %q (binding not mounted?)", step.Type)
		}
		if !plugin.CapabilitiesOf(exec).Allows(pipe.Kind, pipe.Mode) {
			return nil, fmt.Errorf("step %q is not allowed in %s/%s pipeline", step.Type, pipe.Kind, pipe.Mode)
		}
		stepCtx, err := DeriveCall(ctx)
		if err != nil {
			return nil, err
		}
		sys := SysFromState(stepCtx, state, pipe.Name, "")
		out, err := exec.Execute(stepCtx, step, ScopeStepState(state, exec, step, sys))
		if err != nil {
			return nil, err
		}
		state.StepOut[step.ID] = out
		lastOut = out
	}
	return lastOut, nil
}

type inlineSecretResolver struct {
	local    map[string]string
	fallback plugin.ValueResolver
}

func (r *inlineSecretResolver) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == "runner" {
		if v, ok := r.local[key]; ok {
			return v, nil
		}
		return "", fmt.Errorf("runner secret %q not set", key)
	}
	if r.fallback == nil {
		return "", fmt.Errorf("secret provider not configured for namespace %q", namespace)
	}
	return r.fallback.Get(ctx, namespace, key)
}

func copySecrets(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
