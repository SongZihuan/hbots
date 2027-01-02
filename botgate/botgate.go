package botgate

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/botgate/pipeline"
	"github.com/SongZihuan/hbots/botgate/runtime"
	"github.com/SongZihuan/hbots/botgate/script"
	"github.com/SongZihuan/hbots/botgate/store"
	"github.com/SongZihuan/hbots/botgate/supervisor"
	"github.com/SongZihuan/hbots/botgate/workflow"
	"github.com/SongZihuan/hbots/contract"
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
	workflow   *workflow.Runner
	dispatcher *dispatcher
	supervisor *supervisor.Supervisor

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

	wf, err := workflow.NewRunner(workflow.RunnerDeps{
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
		return nil, fmt.Errorf("init durable workflow runner: %w", err)
	}
	sysEmitExec.workflow = wf

	disp := newDispatcher(dispatcherDeps{
		Store:      st,
		Pipelines:  repo,
		Workflow:   wf,
		Runtime:    rtFactory,
		Scripts:    scriptEngine,
		Vars:       vars,
		Secrets:    secrets,
		Executors:  coreExecutors,
		CallLimits: cfg.CallLimits,
	})
	rtFactory.SetGate(disp)
	wf.SetGate(disp)

	sup := supervisor.New()
	reg := &registrar{
		host:    disp,
		mounted: make(map[string]struct{}),
		onStep: func(exec contract.StepExecutor) {
			registry.Register(exec)
			disp.registerStep(exec)
		},
		onVar:    vars.Register,
		onSecret: secrets.Register,
		onBackground: func(name string, fn func(ctx context.Context, host contract.Host) error) {
			sup.Add(name, func(ctx context.Context) error {
				return fn(ctx, disp)
			})
		},
	}

	if err := reg.mount(o.plugins...); err != nil {
		_ = wf.Close()
		_ = st.Close()
		return nil, err
	}

	return &Instance{
		store:      st,
		pipelines:  repo,
		workflow:   wf,
		dispatcher: disp,
		supervisor: sup,
		ready:      make(chan struct{}),
	}, nil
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
	if i == nil || i.dispatcher == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	return i.dispatcher.Command(ctx, req)
}

// Query 同步执行只读的查询型流水线。
func (i *Instance) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	if i == nil || i.dispatcher == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	return i.dispatcher.Query(ctx, req)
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
	if i == nil || i.workflow == nil || i.supervisor == nil {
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
	if err := i.workflow.Start(runCtx); err != nil {
		return fmt.Errorf("start workflow worker: %w", err)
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
		if i.workflow != nil {
			err1 = i.workflow.Close()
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

var _ contract.BackgroundHost = (*Instance)(nil)
