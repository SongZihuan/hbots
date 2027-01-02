package botgate

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/botgate/flow"
	"github.com/SongZihuan/hbots/botgate/pipeline"
	"github.com/SongZihuan/hbots/botgate/runtime"
	"github.com/SongZihuan/hbots/botgate/script"
	"github.com/SongZihuan/hbots/botgate/store"
	"github.com/SongZihuan/hbots/botgate/supervisor"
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

const (
	// stateInit 表示实例已完成初始化，尚未调用 Run。
	stateInit = iota
	// stateRunning 表示实例正在运行 Run。
	stateRunning
	// stateClosed 表示实例已关闭，不可再运行。
	stateClosed
)

// Option 用于在不暴露内部实现类型的情况下自定义内核装配。
type Option func(*options)

// options 保存构造 Instance 时传入的可选配置项。
type options struct {
	plugins []contract.Plugin
}

// WithPlugin 向内核挂载一个 contract.Plugin 插件。
func WithPlugin(p contract.Plugin) Option {
	return func(o *options) {
		if p != nil {
			o.plugins = append(o.plugins, p)
		}
	}
}

// Instance 表示一个已完成装配的 BotGate 内核实例。
type Instance struct {
	store      *store.SQLiteStore
	pipelines  *pipeline.Repo
	flow       commonflow.Engine
	supervisor *supervisor.Supervisor
	callLimits CallLimits

	mu                 sync.Mutex
	state              int
	backgroundsStarted bool
	ready              chan struct{}
	runCancel          context.CancelFunc
	runDone            chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// New 使用调用方填充的 Config 及可选插件装配一个内核实例。
func New(cfg Config, opts ...Option) (*Instance, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	st, err := store.OpenSQLite(cfg.DBPath)
	if err != nil {
		return nil, err
	}

	vars := value.NewRegistry("env")
	secrets := value.NewRegistry("env")
	registry := runtime.NewRegistry()
	rtFactory := runtime.NewFactory(runtime.Deps{
		Vars:     vars,
		Secrets:  secrets,
		Registry: registry,
	})
	scriptEngine := script.NewEngine()

	srcStore := store.NewPipelineDir(cfg.PipelinesDir)
	repo, err := pipeline.NewRepo(srcStore, scriptEngine)
	if err != nil {
		_ = st.Close()
		return nil, err
	}

	coreExecutors, sysEmitExec := newBuiltinSteps(repo)
	for _, exec := range coreExecutors {
		registry.Register(exec)
	}

	fl, err := flow.New(flow.Deps{
		WorkflowsDBPath: cfg.WorkflowsDBPath,
		WorkerName:      cfg.WorkerName,
		Store:           st,
		Vars:            vars,
		Secrets:         secrets,
		Scripts:         scriptEngine,
		Runtime:         rtFactory,
		Registry:        registry,
	})
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("init flow engine: %w", err)
	}
	sysEmitExec.workflow = fl

	sup := supervisor.New()
	inst := &Instance{
		store:      st,
		pipelines:  repo,
		flow:       fl,
		supervisor: sup,
		callLimits: cfg.CallLimits.Normalize(),
		ready:      make(chan struct{}),
	}
	rtFactory.SetGate(inst)

	reg := &registrar{
		host:     inst,
		mounted:  make(map[string]struct{}),
		onStep:   registry.Register,
		onVar:    vars.Register,
		onSecret: secrets.Register,
		onBackground: func(name string, fn func(ctx context.Context, host contract.Host) error) {
			sup.Add(name, func(ctx context.Context) error {
				return fn(ctx, inst)
			})
		},
	}

	if err := reg.mount(o.plugins...); err != nil {
		_ = fl.Close()
		_ = st.Close()
		return nil, err
	}

	return inst, nil
}

// ValidatePipeline 解析并校验一段 Starlark 流水线脚本，不修改运行时状态。
func ValidatePipeline(fileName, source string) (*Pipeline, error) {
	return script.ParseStarlark(fileName, source)
}

// ListPipelines 按名称排序返回当前已加载的全部流水线。
func (i *Instance) ListPipelines(ctx context.Context) ([]*Pipeline, error) {
	if i == nil || i.pipelines == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	pipes, err := i.pipelines.List(ctx)
	if err == nil {
		sort.Slice(pipes, func(a, b int) bool { return pipes[a].Name < pipes[b].Name })
	}
	return pipes, err
}

// GetPipeline 按名称返回当前已加载的流水线。
func (i *Instance) GetPipeline(ctx context.Context, name string) (*Pipeline, error) {
	if i == nil || i.pipelines == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	return i.pipelines.Get(ctx, name)
}

// ReloadPipelines 从配置目录原子地重新加载全部 *.star 流水线。
func (i *Instance) ReloadPipelines() error {
	if i == nil || i.pipelines == nil {
		return fmt.Errorf("botgate instance is nil")
	}
	return i.pipelines.Reload(context.Background())
}

// Command 执行会变更状态的命令型流水线（同步快路径或持久化异步执行）。
func (i *Instance) Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	if i == nil || i.pipelines == nil || i.flow == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	pipe, err := i.resolvePipeline(ctx, req.PipelineName, commonpipeline.KindCommand)
	if err != nil {
		return nil, err
	}
	ctx = i.prepareCallContext(ctx, pipe)
	return i.flow.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// Query 同步执行只读的查询型流水线。
func (i *Instance) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	if i == nil || i.pipelines == nil || i.flow == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	pipe, err := i.resolvePipeline(ctx, req.PipelineName, commonpipeline.KindQuery)
	if err != nil {
		return nil, err
	}
	ctx = i.prepareCallContext(ctx, pipe)
	return i.flow.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// resolvePipeline 按名称从缓存加载流水线并校验其声明及与期望类型是否匹配。
func (i *Instance) resolvePipeline(ctx context.Context, name string, expectedKind commonpipeline.PipelineKind) (*Pipeline, error) {
	pipe, err := i.pipelines.Get(ctx, name)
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

// prepareCallContext 为本次调用挂载或收紧调用预算。
func (i *Instance) prepareCallContext(ctx context.Context, pipe *Pipeline) context.Context {
	budget := callctx.FromContext(ctx)
	if budget == nil {
		budget = callctx.New(i.callLimits)
	}
	budget = budget.Tighten(pipe.MaxDepth, pipe.MaxCalls)
	return callctx.WithBudget(ctx, budget)
}

// AddBackground 注册一个受托管的后台循环任务；仅在 Run 调用之前生效。
func (i *Instance) AddBackground(name string, fn func(context.Context) error) {
	if i == nil || i.supervisor == nil || fn == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != stateInit {
		return
	}
	i.supervisor.Add(name, fn)
}

// Ready 返回一个在持久化工作流 Worker 启动完成后关闭的通道。
func (i *Instance) Ready() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.ready
}

// Run 启动内核并阻塞，直至 ctx 被取消或某个后台任务失败。
func (i *Instance) Run(ctx context.Context) error {
	if i == nil || i.flow == nil || i.supervisor == nil {
		return fmt.Errorf("botgate instance is nil")
	}
	i.mu.Lock()
	if i.state != stateInit {
		i.mu.Unlock()
		return fmt.Errorf("botgate instance is not runnable")
	}
	runCtx, cancel := context.WithCancel(ctx)
	i.runCancel, i.runDone, i.state = cancel, make(chan struct{}), stateRunning
	done := i.runDone
	i.mu.Unlock()
	defer func() {
		cancel()
		close(done)
	}()

	if err := runCtx.Err(); err != nil {
		return err
	}
	if err := i.flow.Start(runCtx); err != nil {
		return fmt.Errorf("start flow worker: %w", err)
	}
	i.mu.Lock()
	i.backgroundsStarted = true
	ready := i.ready
	i.mu.Unlock()
	if ready != nil {
		close(ready)
	}
	return i.supervisor.Run(runCtx)
}

// Close 停止运行中的 Run、释放插件后台资源并关闭底层存储与工作流引擎，可重复安全调用。
// 请勿在受托管后台任务或请求处理器内调用 Close，而应取消传入 Run 的 context。
func (i *Instance) Close() error {
	if i == nil {
		return nil
	}
	i.closeOnce.Do(func() {
		i.mu.Lock()
		i.state = stateClosed
		cancel, done := i.runCancel, i.runDone
		i.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
		i.mu.Lock()
		started := i.backgroundsStarted
		i.mu.Unlock()
		if !started && i.supervisor != nil {
			drainCtx, stop := context.WithCancel(context.Background())
			stop()
			i.supervisor.StartAsync(drainCtx)
		}
		if i.supervisor != nil {
			i.supervisor.Wait()
		}
		var err1, err2 error
		if i.flow != nil {
			err1 = i.flow.Close()
		}
		if i.store != nil {
			err2 = i.store.Close()
		}
		if err1 != nil {
			i.closeErr = err1
		} else {
			i.closeErr = err2
		}
	})
	return i.closeErr
}

var (
	_ commonpipeline.Gate     = (*Instance)(nil)
	_ contract.BackgroundHost = (*Instance)(nil)
)
