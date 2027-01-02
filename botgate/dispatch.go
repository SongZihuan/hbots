package botgate

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/botgate/internal/workflow"
	"github.com/SongZihuan/hbots/contract"
)

// RunStatus 表示一次流水线运行的生命周期状态。
type RunStatus = commonpipeline.RunStatus

const (
	// RunPending 表示运行已创建但尚未开始执行。
	RunPending = commonpipeline.RunPending
	// RunRunning 表示运行正在执行中。
	RunRunning = commonpipeline.RunRunning
	// RunWaiting 表示运行正在等待定时器或外部事件。
	RunWaiting = commonpipeline.RunWaiting
	// RunCompleted 表示运行已成功完成。
	RunCompleted = commonpipeline.RunCompleted
	// RunCancelled 表示运行已被取消。
	RunCancelled = commonpipeline.RunCancelled
	// RunFailed 表示运行因错误而失败。
	RunFailed = commonpipeline.RunFailed
)

// ExecuteRequest 是 Command 与 Query 执行的统一输入类型。
type ExecuteRequest = commonpipeline.ExecuteRequest

// ExecuteResult 是 Command 与 Query 执行的统一输出类型。
type ExecuteResult = commonpipeline.ExecuteResult

// Pipeline 是解析后的流水线定义。
type Pipeline = commonpipeline.Pipeline

// Command 与 Query 可能返回的标准哨兵错误。
var (
	// ErrUnauthorized 表示调用未通过身份认证。
	ErrUnauthorized = commonpipeline.ErrUnauthorized
	// ErrForbidden 表示调用方没有执行权限。
	ErrForbidden = commonpipeline.ErrForbidden
	// ErrNotFound 表示目标流水线或运行记录不存在。
	ErrNotFound = commonpipeline.ErrNotFound
	// ErrInvalidState 表示当前状态不允许执行请求的操作。
	ErrInvalidState = commonpipeline.ErrInvalidState
	// ErrInvalidKind 表示流水线类型或模式不合法，或与调用入口不匹配。
	ErrInvalidKind = commonpipeline.ErrInvalidKind
	// ErrNotImplemented 表示功能尚未实现。
	ErrNotImplemented = commonpipeline.ErrNotImplemented
	// ErrCallLimitExceeded 表示超出调用深度或调用次数上限。
	ErrCallLimitExceeded = commonpipeline.ErrCallLimitExceeded
	// ErrGuardDenied 表示流水线的 guard* 门禁阶段拒绝了本次执行。
	ErrGuardDenied = commonpipeline.ErrGuardDenied
)

type idGenerator func() string

type workflowStarter interface {
	StartRun(ctx context.Context, req workflow.StartRunRequest) error
}

// dispatcher 是 BotGate 的命令/查询调度器（原 internal/core.Engine），
// 负责组装调用预算 ctx、执行异步前置门禁预检、选择同步或异步路径并记录 runs 状态。
type dispatcher struct {
	store      commonstore.RunStore
	pipelines  commonpipeline.Repository
	runtime    workflowStarter
	scripts    commonscript.Engine
	vars       contract.ValueResolver
	secrets    contract.ValueResolver
	mu         sync.RWMutex
	executors  map[string]contract.StepExecutor
	newID      idGenerator
	callLimits CallLimits
}

type dispatcherDeps struct {
	Store      commonstore.RunStore
	Pipelines  commonpipeline.Repository
	Workflow   workflowStarter
	Scripts    commonscript.Engine
	Vars       contract.ValueResolver
	Secrets    contract.ValueResolver
	Executors  []contract.StepExecutor
	NewID      idGenerator
	CallLimits CallLimits
}

var _ commonpipeline.Gate = (*dispatcher)(nil)

func newDispatcher(deps dispatcherDeps) *dispatcher {
	execMap := make(map[string]contract.StepExecutor, len(deps.Executors))
	for _, ex := range deps.Executors {
		execMap[ex.Type()] = ex
	}
	idGen := deps.NewID
	if idGen == nil {
		idGen = func() string {
			return fmt.Sprintf("%d", time.Now().UnixNano())
		}
	}
	return &dispatcher{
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

func (d *dispatcher) prepareCallContext(ctx context.Context, pipe *Pipeline) context.Context {
	budget := callctx.FromContext(ctx)
	if budget == nil {
		budget = callctx.New(d.callLimits)
	}
	budget = budget.Tighten(pipe.MaxDepth, pipe.MaxCalls)
	return callctx.WithBudget(ctx, budget)
}

func (d *dispatcher) registerStep(exec contract.StepExecutor) {
	d.mu.Lock()
	d.executors[exec.Type()] = exec
	d.mu.Unlock()
}

func (d *dispatcher) Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipe, err := d.resolvePipeline(ctx, req.PipelineName, commonpipeline.KindCommand)
	if err != nil {
		return nil, err
	}
	ctx = d.prepareCallContext(ctx, pipe)

	// 异步 Starlark 流水线在创建运行记录和返回 202 Accepted 之前，
	// 先同步执行开头的 guard_* 阶段以实现快速失败预检。
	var (
		startStage int
		runVars    map[string]string
		runSecrets = copySecrets(req.Secrets)
	)
	if pipe.ShouldRunAsync() && pipe.Script != "" && d.scripts != nil {
		preState := &contract.StepState{
			Inputs:  req.Inputs,
			Vars:    value.AttachSys(d.vars, value.SysValues("", pipe.Name, "", "")),
			Secrets: d.secrets,
		}
		preRes, err := d.scripts.RunPreFlightGuards(ctx, pipe, preState, req.Secrets)
		if err != nil {
			return nil, err
		}
		startStage = preRes.NextStage
		runVars = preRes.RunVars
		runSecrets = preRes.RunSecrets
	}

	now := time.Now().UTC()
	run := &commonpipeline.Run{
		ID:           d.newID(),
		PipelineName: pipe.Name,
		ActorID:      runVars["actor_id"],
		Inputs:       req.Inputs,
		Status:       RunPending,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := d.store.CreateRun(ctx, run); err != nil {
		return nil, err
	}

	if !pipe.ShouldRunAsync() {
		return d.executeSyncCommand(ctx, pipe, run, req.Secrets)
	}

	if err := d.runtime.StartRun(ctx, workflow.StartRunRequest{
		RunID:      run.ID,
		Pipeline:   pipe,
		Inputs:     req.Inputs,
		RunVars:    runVars,
		RunSecrets: runSecrets,
		Budget:     callctx.FromContext(ctx).Snapshot(),
		CallChain:  contract.CallChainFromContext(ctx),
		StartStage: startStage,
	}); err != nil {
		_ = d.store.UpdateRunStatus(ctx, run.ID, RunFailed, err.Error())
		return nil, err
	}

	return &ExecuteResult{
		RunID:  run.ID,
		Status: RunPending,
	}, nil
}

func (d *dispatcher) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipe, err := d.resolvePipeline(ctx, req.PipelineName, commonpipeline.KindQuery)
	if err != nil {
		return nil, err
	}
	ctx = d.prepareCallContext(ctx, pipe)

	state := &contract.StepState{
		Inputs:  req.Inputs,
		StepOut: make(map[string]map[string]any, len(pipe.Steps)),
		Vars:    value.AttachSys(d.vars, value.SysValues("", pipe.Name, "", "")),
		Secrets: d.secrets,
	}
	out, err := d.runInline(ctx, pipe, state, req.Secrets)
	if err != nil {
		return nil, err
	}

	return &ExecuteResult{
		Status: RunCompleted,
		Output: out,
	}, nil
}

func (d *dispatcher) resolvePipeline(ctx context.Context, name string, expectedKind commonpipeline.PipelineKind) (*Pipeline, error) {
	pipe, err := d.pipelines.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := pipe.Validate(); err != nil {
		return nil, fmt.Errorf("%w: pipeline %q: %v", ErrInvalidKind, pipe.Name, err)
	}
	if pipe.EffectiveKind() != expectedKind {
		return nil, fmt.Errorf("%w: pipeline %q is a %s, cannot invoke as %s",
			ErrInvalidKind, pipe.Name, pipe.EffectiveKind(), expectedKind)
	}
	return pipe, nil
}

func (d *dispatcher) executeSyncCommand(ctx context.Context, pipe *Pipeline, run *commonpipeline.Run, secrets map[string]string) (*ExecuteResult, error) {
	if err := d.store.UpdateRunStatus(ctx, run.ID, RunRunning, ""); err != nil {
		return nil, err
	}

	state := &contract.StepState{
		Run:     runMeta(run),
		Inputs:  run.Inputs,
		StepOut: make(map[string]map[string]any, len(pipe.Steps)),
		Vars:    value.AttachSys(d.vars, value.SysValues(run.ID, pipe.Name, "", run.ActorID)),
		Secrets: d.secrets,
	}

	out, err := d.runInline(ctx, pipe, state, secrets)
	if err != nil {
		_ = d.store.UpdateRunStatus(ctx, run.ID, RunFailed, err.Error())
		return nil, err
	}

	if err := d.store.UpdateRunStatus(ctx, run.ID, RunCompleted, ""); err != nil {
		return nil, err
	}

	return &ExecuteResult{
		RunID:  run.ID,
		Status: RunCompleted,
		Output: out,
	}, nil
}

func (d *dispatcher) runInline(ctx context.Context, pipe *Pipeline, state *contract.StepState, secrets map[string]string) (map[string]any, error) {
	if pipe.Script != "" {
		if d.scripts == nil {
			return nil, fmt.Errorf("starlark script runner not configured")
		}
		return d.scripts.RunSync(ctx, pipe, state, secrets)
	}

	// 内置步骤型流水线同样通过 runner 命名空间接收传入的密钥。
	if len(secrets) > 0 {
		state.Secrets = &inlineSecretResolver{local: secrets, fallback: state.Secrets}
	}

	var lastOut map[string]any
	for _, step := range pipe.Steps {
		d.mu.RLock()
		exec, ok := d.executors[step.Type]
		d.mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("unknown step type %q (binding not mounted?)", step.Type)
		}
		if !contract.CapabilitiesOf(exec).Allows(pipe.Kind, pipe.Mode) {
			return nil, fmt.Errorf("step %q is not allowed in %s/%s pipeline", step.Type, pipe.Kind, pipe.Mode)
		}
		stepCtx, err := callctx.Derive(ctx)
		if err != nil {
			return nil, err
		}
		sys := value.SysFromState(stepCtx, state, pipe.Name, "")
		out, err := exec.Execute(stepCtx, step, value.ScopeStepState(state, exec, step, sys))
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
	fallback contract.ValueResolver
}

func (r *inlineSecretResolver) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == value.RunNamespace {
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

func runMeta(r *commonpipeline.Run) *contract.RunMeta {
	if r == nil {
		return nil
	}
	return &contract.RunMeta{
		ID:           r.ID,
		PipelineName: r.PipelineName,
		ActorID:      r.ActorID,
		Inputs:       r.Inputs,
	}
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
