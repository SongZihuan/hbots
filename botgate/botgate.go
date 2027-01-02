package botgate

import (
	"context"
	"sync"

	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/value"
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

var (
	_ commonpipeline.Gate     = (*Instance)(nil)
	_ contract.BackgroundHost = (*Instance)(nil)
)
