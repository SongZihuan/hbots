package botgate

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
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

// dispatcher 是过渡期的命令/查询调度器（将在下一阶段移除并并入 botgate.go），
// 仅负责查找流水线、校验类型、附加调用预算并委托给 flow 统一入口。
type dispatcher struct {
	pipelines  commonpipeline.Repository
	flow       commonflow.Engine
	callLimits CallLimits
}

// dispatcherDeps 汇总构造 dispatcher 所需的全部依赖。
type dispatcherDeps struct {
	Pipelines  commonpipeline.Repository
	Flow       commonflow.Engine
	CallLimits CallLimits
}

var _ commonpipeline.Gate = (*dispatcher)(nil)

// newDispatcher 根据依赖创建命令与查询调度器。
func newDispatcher(deps dispatcherDeps) *dispatcher {
	return &dispatcher{
		pipelines:  deps.Pipelines,
		flow:       deps.Flow,
		callLimits: deps.CallLimits.Normalize(),
	}
}

// prepareCallContext 为本次调用挂载或收紧调用预算。
func (d *dispatcher) prepareCallContext(ctx context.Context, pipe *Pipeline) context.Context {
	budget := callctx.FromContext(ctx)
	if budget == nil {
		budget = callctx.New(d.callLimits)
	}
	budget = budget.Tighten(pipe.MaxDepth, pipe.MaxCalls)
	return callctx.WithBudget(ctx, budget)
}

// resolvePipeline 按名称加载流水线并校验其声明及与期望类型是否匹配。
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

// Command 校验并委托 flow 统一入口执行命令型流水线。
func (d *dispatcher) Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipe, err := d.resolvePipeline(ctx, req.PipelineName, commonpipeline.KindCommand)
	if err != nil {
		return nil, err
	}
	ctx = d.prepareCallContext(ctx, pipe)
	return d.flow.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// Query 校验并委托 flow 统一入口执行只读查询型流水线。
func (d *dispatcher) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipe, err := d.resolvePipeline(ctx, req.PipelineName, commonpipeline.KindQuery)
	if err != nil {
		return nil, err
	}
	ctx = d.prepareCallContext(ctx, pipe)
	return d.flow.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}
