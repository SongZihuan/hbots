package runtime

import (
	"context"
	"time"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	"github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

// Runtime 将确定性脚本执行连接到同步内联运行器或持久化工作流运行时。
// 接口仅使用普通 Go 类型，不依赖任何脚本语言实现。
type Runtime interface {
	RunID() string
	PipelineName() string
	StageName() string
	PipelineKind() pipeline.PipelineKind
	ExecutionMode() pipeline.ExecutionMode
	Log(msg string) error
	GetVar(namespace, key string) (string, error)
	SetRunnerVar(key, value string) error
	CallBinding(stepType string, args map[string]any, kind pipeline.PipelineKind, mode pipeline.ExecutionMode) (map[string]any, error)
	Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error)
	Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error)
	FilterRunnerSecrets(keys []string) map[string]string
	Sleep(d time.Duration) error
	WaitEvent(event, matchKey string, timeout time.Duration) (map[string]any, bool, error)
	ListBindingTypes(kind pipeline.PipelineKind, mode pipeline.ExecutionMode) []string
}

// StageAware 允许 Runtime 记录当前正在执行的脚本阶段名称，供步骤读取 sys.stage。
type StageAware interface {
	UseStage(name string)
}

// StepCall 描述一次插件步骤执行请求，供进程内直连或确定性 Activity 复用。
type StepCall struct {
	RunID        string
	PipelineName string
	ActorID      string
	Kind         pipeline.PipelineKind
	Mode         pipeline.ExecutionMode
	Inputs       map[string]any
	Budget       *callctx.Snapshot
	CallChain    []contract.CallFrame
	RunVars      map[string]string
	RunSecrets   map[string]string
	Stage        string
	Step         contract.StepSpec
}

// StepResult 携带单个插件步骤执行后的输出以及作用域变量与密钥增量。
type StepResult struct {
	Output          map[string]any
	RunVarsDelta    map[string]string
	RunSecretsDelta map[string]string
}

// SubPipelineCall 描述一次子查询或子命令流水线调用请求。
type SubPipelineCall struct {
	PipelineName string
	Inputs       map[string]any
	Secrets      map[string]string
	Budget       *callctx.Snapshot
	CallChain    []contract.CallFrame
}

// Hooks 允许编排方注入等待原语（Sleep、WaitEvent）以及异步工作流所需的确定性委托钩子。
// 除 Sleep 与 WaitEvent 外，其余钩子留空时会回退到 Factory 的进程内直连实现。
type Hooks struct {
	Log             func(pipelineName, runID, msg string) error
	GetVar          func(namespace, key string) (string, error)
	ExecuteStep     func(call StepCall) (StepResult, error)
	QueryPipeline   func(call SubPipelineCall) (map[string]any, error)
	CommandPipeline func(call SubPipelineCall) (map[string]any, error)
	Sleep           func(d time.Duration) error
	WaitEvent       func(event, matchKey string, timeout time.Duration) (map[string]any, bool, error)
}

// SessionOptions 定义创建单个运行时会话所需的上下文与初始状态。
type SessionOptions struct {
	RunID          string
	Pipeline       *pipeline.Pipeline
	Mode           pipeline.ExecutionMode
	ActorID        string
	Inputs         map[string]any
	InitialVars    map[string]string
	InitialSecrets map[string]string
	Budget         *callctx.Snapshot
	CallChain      []contract.CallFrame
	Hooks          Hooks
}

// Session 表示一次流水线执行期间可复用的运行时会话，支持导出 runner 变量与密钥快照。
type Session interface {
	Runtime
	StageAware
	RunVarsSnapshot() map[string]string
	RunSecretsSnapshot() map[string]string
}

// Factory 提供同步与异步编排共用的运行时能力：会话创建、阶段门禁包装与单次步骤/子流水线执行。
type Factory interface {
	NewSession(ctx context.Context, opts SessionOptions) Session
	ForStage(parent Runtime, stageName string, isGuard bool) Runtime
	Log(pipelineName, runID, msg string) error
	GetVar(ctx context.Context, namespace, key string) (string, error)
	ExecuteStep(ctx context.Context, call StepCall) (StepResult, error)
	ExecuteQuery(ctx context.Context, call SubPipelineCall) (map[string]any, error)
	ExecuteCommand(ctx context.Context, call SubPipelineCall) (map[string]any, error)
}
