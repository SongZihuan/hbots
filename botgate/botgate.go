package botgate

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/thejerf/suture/v4"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/botgate/flow"
	"github.com/SongZihuan/hbots/botgate/pipeline"
	"github.com/SongZihuan/hbots/botgate/runtime"
	"github.com/SongZihuan/hbots/botgate/script"
	"github.com/SongZihuan/hbots/botgate/store"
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
	// stateInit 表示实例已完成构造，尚未调用 Serve。
	stateInit = iota
	// stateStarting 表示实例正在 Serve 中打开资源并等待工作流 Worker 就绪。
	stateStarting
	// stateRunning 表示实例已在 Serve 中就绪并对外提供服务。
	stateRunning
	// stateStopped 表示实例的 Serve 已退出并完成资源清理，不可再运行。
	stateStopped
)

// backgroundTask 保存一个在 Serve 前注册的具名后台任务。
type backgroundTask struct {
	name string
	fn   func(context.Context) error
}

// flowService 将 common/flow.Engine 适配为 suture.Service。
// 当底层异步编排引擎在 ctx 未取消时启动失败或异常退出，将返回包装了
// suture.ErrTerminateSupervisorTree 的错误以终止整个 Serve 托管树。
type flowService struct {
	engine  commonflow.Engine
	onReady func()
}

// String 返回编排引擎服务的日志名称。
func (s flowService) String() string { return "botgate.flow" }

// Serve 监听底层编排引擎就绪信号并阻塞执行其 Serve 循环。
func (s flowService) Serve(ctx context.Context) error {
	done := make(chan struct{})
	var readyWG sync.WaitGroup
	readyWG.Add(1)
	go func() {
		defer readyWG.Done()
		select {
		case <-s.engine.Ready():
			if ctx.Err() == nil && s.onReady != nil {
				s.onReady()
			}
		case <-done:
		}
	}()
	err := s.engine.Serve(ctx)
	close(done)
	readyWG.Wait()
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("%w: flow engine: %w", suture.ErrTerminateSupervisorTree, err)
	}
	return err
}

// bgService 将 func(ctx) error 后台任务适配为 suture.Service，
// 并在实例就绪后再启动任务以避免任务初始化阶段触发 ErrInvalidState。
type bgService struct {
	name  string
	ready <-chan struct{}
	fn    func(context.Context) error
}

// String 返回后台任务的日志名称。
func (s bgService) String() string {
	if s.name == "" {
		return "botgate.background"
	}
	return s.name
}

// Serve 等待内核就绪或 ctx 取消，随后执行受 suture 托管的后台任务函数。
func (s bgService) Serve(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ready:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fn(ctx)
}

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

// Instance 表示一个已完成构造的 BotGate 内核实例。
// 调用方通过阻塞式的 Serve(ctx) 打开底层资源并启动后台托管；
// Serve 就绪前或返回后调用执行与流水线查询方法将返回 ErrInvalidState。
type Instance struct {
	cfg          Config
	callLimits   CallLimits
	vars         *value.Registry
	secrets      *value.Registry
	scriptEngine *script.Engine
	rtFactory    *runtime.Factory
	sysListExec  *sysListPipelinesExecutor
	sysEmitExec  *sysEmitEventExecutor

	store     *store.SQLiteStore
	pipelines *pipeline.Repo
	flow      commonflow.Engine

	mu          sync.Mutex
	state       int
	backgrounds []backgroundTask
	ready       chan struct{}
	opsWG       sync.WaitGroup
}

// New 使用调用方填充的 Config 及可选插件构造并校验一个内核实例。
// New 只做纯内存构造与插件注册，不打开数据库、不读取流水线目录、不启动 goroutine，无外部副作用。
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

	vars := value.NewRegistry("env")
	secrets := value.NewRegistry("env")
	registry := runtime.NewRegistry()
	rtFactory := runtime.NewFactory(runtime.Deps{
		Vars:     vars,
		Secrets:  secrets,
		Registry: registry,
	})
	scriptEngine := script.NewEngine()

	coreExecutors, sysListExec, sysEmitExec := newBuiltinSteps()
	for _, exec := range coreExecutors {
		registry.Register(exec)
	}

	inst := &Instance{
		cfg:          cfg,
		callLimits:   cfg.CallLimits.Normalize(),
		vars:         vars,
		secrets:      secrets,
		scriptEngine: scriptEngine,
		rtFactory:    rtFactory,
		sysListExec:  sysListExec,
		sysEmitExec:  sysEmitExec,
		state:        stateInit,
		ready:        make(chan struct{}),
	}
	rtFactory.SetGate(inst)

	reg := &registrar{
		host:     inst,
		mounted:  make(map[string]struct{}),
		onStep:   registry.Register,
		onVar:    vars.Register,
		onSecret: secrets.Register,
		onBackground: func(name string, fn func(ctx context.Context, host contract.Host) error) {
			inst.backgrounds = append(inst.backgrounds, backgroundTask{
				name: name,
				fn: func(ctx context.Context) error {
					return fn(ctx, inst)
				},
			})
		},
	}

	if err := reg.mount(o.plugins...); err != nil {
		return nil, err
	}

	return inst, nil
}

// ValidatePipeline 解析并校验一段 Starlark 流水线脚本，不修改运行时状态。
func ValidatePipeline(fileName, source string) (*Pipeline, error) {
	return script.ParseStarlark(fileName, source)
}

// ValidatePipelineDir 读取 dir 下全部 *.star 流水线脚本并逐个解析、校验与检测重名。
// 该函数为纯校验入口，不打开数据库、不启动 goroutine，也不修改运行时状态；
// 目录为空、不存在、不可读、任意脚本解析或校验失败，或存在重名流水线时均返回错误。
func ValidatePipelineDir(dir string) error {
	_, err := pipeline.Load(context.Background(), store.NewPipelineDir(dir), script.NewEngine())
	return err
}

// beginOp 校验实例处于运行态并登记一个在途外部调用，返回当次调用可用的仓储与编排引擎。
func (i *Instance) beginOp() (*pipeline.Repo, commonflow.Engine, func(), error) {
	if i == nil {
		return nil, nil, nil, fmt.Errorf("%w: botgate instance is nil", ErrInvalidState)
	}
	i.mu.Lock()
	if i.state != stateRunning || i.pipelines == nil || i.flow == nil {
		i.mu.Unlock()
		return nil, nil, nil, fmt.Errorf("%w: botgate instance is not running", ErrInvalidState)
	}
	pipelines := i.pipelines
	fl := i.flow
	i.opsWG.Add(1)
	i.mu.Unlock()
	return pipelines, fl, i.opsWG.Done, nil
}

// ListPipelines 按名称排序返回当前已加载的全部流水线。
func (i *Instance) ListPipelines(ctx context.Context) ([]*Pipeline, error) {
	pipelines, _, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	pipes, err := pipelines.List(ctx)
	if err == nil {
		sort.Slice(pipes, func(a, b int) bool { return pipes[a].Name < pipes[b].Name })
	}
	return pipes, err
}

// GetPipeline 按名称返回当前已加载的流水线。
func (i *Instance) GetPipeline(ctx context.Context, name string) (*Pipeline, error) {
	pipelines, _, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	return pipelines.Get(ctx, name)
}

// ReloadPipelines 从配置目录原子地重新加载全部 *.star 流水线。
func (i *Instance) ReloadPipelines() error {
	pipelines, _, done, err := i.beginOp()
	if err != nil {
		return err
	}
	defer done()
	return pipelines.Reload(context.Background())
}

// Command 执行会变更状态的命令型流水线（同步快路径或持久化异步执行）。
func (i *Instance) Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipelines, fl, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	pipe, err := i.resolvePipeline(ctx, pipelines, req.PipelineName, commonpipeline.KindCommand)
	if err != nil {
		return nil, err
	}
	ctx = i.prepareCallContext(ctx, pipe)
	return fl.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// Query 同步执行只读的查询型流水线。
func (i *Instance) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipelines, fl, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	pipe, err := i.resolvePipeline(ctx, pipelines, req.PipelineName, commonpipeline.KindQuery)
	if err != nil {
		return nil, err
	}
	ctx = i.prepareCallContext(ctx, pipe)
	return fl.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// resolvePipeline 按名称从缓存加载流水线并校验其声明及与期望类型是否匹配。
func (i *Instance) resolvePipeline(ctx context.Context, pipelines *pipeline.Repo, name string, expectedKind commonpipeline.PipelineKind) (*Pipeline, error) {
	pipe, err := pipelines.Get(ctx, name)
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

// AddBackground 注册一个受 suture 托管的后台循环任务；仅在 Serve 调用之前生效。
// 语义：
//   - 任务返回普通错误或发生 panic 时，由 suture 按默认策略退避重启；
//   - 任务返回 suture.ErrTerminateSupervisorTree（或包装它）时，整个 Serve 托管树会终止并返回该错误；
//   - 任务返回 suture.ErrDoNotRestart（或包装它）时，该任务停止且不再重启。
func (i *Instance) AddBackground(name string, fn func(context.Context) error) {
	if i == nil || fn == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != stateInit {
		return
	}
	i.backgrounds = append(i.backgrounds, backgroundTask{name: name, fn: fn})
}

// Ready 返回一个在持久化工作流 Worker 启动完成后关闭的通道。
func (i *Instance) Ready() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.ready
}

// Serve 打开数据库、加载流水线、启动 suture.Supervisor 托管异步编排引擎与后台任务并关闭 Ready 通道，
// 阻塞直至 ctx 被取消或发生致命错误；返回前会等待所有在途操作结束并释放全部资源。
// 同一实例只能调用一次 Serve。
// 后台托管语义：
//   - 后台任务返回普通错误或 panic 时，由 suture 按默认策略重启并退避；
//   - 后台任务返回 suture.ErrTerminateSupervisorTree（或包装它）时，整个 Serve 终止并返回该错误；
//   - 后台任务返回 suture.ErrDoNotRestart（或包装它）时，该任务停止且不再重启；
//   - AddBackground 仅在 Serve 调用之前生效。
func (i *Instance) Serve(ctx context.Context) (retErr error) {
	if i == nil {
		return fmt.Errorf("%w: botgate instance is nil", ErrInvalidState)
	}
	i.mu.Lock()
	if i.state != stateInit {
		i.mu.Unlock()
		return fmt.Errorf("%w: botgate instance can only be served once", ErrInvalidState)
	}
	i.state = stateStarting
	backgrounds := append([]backgroundTask(nil), i.backgrounds...)
	i.mu.Unlock()

	var (
		st *store.SQLiteStore
		fl commonflow.Engine
	)
	defer func() {
		i.mu.Lock()
		i.state = stateStopped
		i.mu.Unlock()

		i.opsWG.Wait()

		if i.sysListExec != nil {
			i.sysListExec.setPipelines(nil)
		}
		if i.sysEmitExec != nil {
			i.sysEmitExec.setWorkflow(nil)
		}
		i.mu.Lock()
		i.store = nil
		i.pipelines = nil
		i.flow = nil
		i.mu.Unlock()

		var closeErrs []error
		if fl != nil {
			if err := fl.Close(); err != nil {
				closeErrs = append(closeErrs, err)
			}
		}
		if st != nil {
			if err := st.Close(); err != nil {
				closeErrs = append(closeErrs, err)
			}
		}
		if len(closeErrs) > 0 {
			retErr = errors.Join(retErr, errors.Join(closeErrs...))
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	var err error
	st, err = store.OpenSQLite(i.cfg.DBPath)
	if err != nil {
		return err
	}
	repo, err := pipeline.NewRepo(store.NewPipelineDir(i.cfg.PipelinesDir), i.scriptEngine)
	if err != nil {
		return err
	}
	fl, err = flow.New(flow.Deps{
		WorkflowsDBPath: i.cfg.WorkflowsDBPath,
		WorkerName:      i.cfg.WorkerName,
		Store:           st,
		Vars:            i.vars,
		Secrets:         i.secrets,
		Scripts:         i.scriptEngine,
		Runtime:         i.rtFactory,
	})
	if err != nil {
		return fmt.Errorf("init flow engine: %w", err)
	}

	if i.sysListExec != nil {
		i.sysListExec.setPipelines(repo)
	}
	if i.sysEmitExec != nil {
		i.sysEmitExec.setWorkflow(fl)
	}
	i.mu.Lock()
	i.store = st
	i.pipelines = repo
	i.flow = fl
	i.mu.Unlock()

	var readyOnce sync.Once
	markReady := func() {
		readyOnce.Do(func() {
			i.mu.Lock()
			if i.state == stateStarting {
				i.state = stateRunning
				close(i.ready)
			}
			i.mu.Unlock()
		})
	}

	sup := suture.NewSimple("botgate")
	sup.Add(flowService{
		engine:  fl,
		onReady: markReady,
	})
	for _, bg := range backgrounds {
		sup.Add(bgService{
			name:  bg.name,
			ready: i.ready,
			fn:    bg.fn,
		})
	}

	serveErr := sup.Serve(ctx)
	if serveErr == nil && ctx.Err() != nil {
		serveErr = ctx.Err()
	}
	return serveErr
}

var (
	_ commonpipeline.Gate     = (*Instance)(nil)
	_ contract.BackgroundHost = (*Instance)(nil)
)
