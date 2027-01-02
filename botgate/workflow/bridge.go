package workflow

import (
	"fmt"
	"time"

	"github.com/cschleiden/go-workflows/workflow"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// workflowBridge 基于确定性的 go-workflows Activity、Timer 与 Signal 实现 common/script.HostBridge。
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

// UseStage 记录当前正在执行的阶段名称。
func (b *workflowBridge) UseStage(name string) { b.stage = name }

// deriveBudget 从当前工作流调用预算派生子快照。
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

// RunID 返回当前工作流对应的运行 ID。
func (b *workflowBridge) RunID() string { return b.in.RunID }

// PipelineName 返回当前流水线名称。
func (b *workflowBridge) PipelineName() string { return b.in.PipelineName }

// StageName 返回当前正在执行的阶段名称。
func (b *workflowBridge) StageName() string { return b.stage }

// PipelineKind 返回当前流水线类型，缺省为 KindCommand。
func (b *workflowBridge) PipelineKind() commonpipeline.PipelineKind {
	if b.in.Kind != "" {
		return b.in.Kind
	}
	return commonpipeline.KindCommand
}

// ExecutionMode 返回当前执行模式，缺省为 ModeAsync。
func (b *workflowBridge) ExecutionMode() commonpipeline.ExecutionMode {
	if b.in.Mode != "" {
		return b.in.Mode
	}
	return commonpipeline.ModeAsync
}

// Log 通过确定性 Activity 输出日志消息。
func (b *workflowBridge) Log(msg string) error {
	_, err := workflow.ExecuteActivity[bool](b.wfCtx, singleAttemptOpts, b.rt.actLog, logIn{
		PipelineName: b.in.PipelineName,
		RunID:        b.in.RunID,
		Message:      msg,
	}).Get(b.wfCtx)
	return err
}

// GetVar 读取 sys、runner 本地映射，或通过 Activity 查询外部变量提供器。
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

// SetRunnerVar 更新当前工作流内存中的 runner 变量映射。
func (b *workflowBridge) SetRunnerVar(key, value string) error {
	b.runVars[key] = value
	return nil
}

// CallBinding 通过确定性 Activity 执行插件步骤并合并返回的 runner 变量与密钥增量。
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

// Query 通过确定性 Activity 派生预算并调用只读子查询流水线。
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

// Command 通过确定性 Activity 派生预算并调用子命令流水线。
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

// FilterRunnerSecrets 按白名单筛选当前工作流作用域内的密钥。
func (b *workflowBridge) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := b.runSecrets[k]; ok {
			out[k] = v
		}
	}
	return out
}

// Sleep 将运行状态置为 waiting 并调度持久化定时器挂起指定时长。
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

// WaitEvent 持久化事件监听并等待外部信号到达或超时，随后清理监听并恢复 running 状态。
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

// ListBindingTypes 返回注册表中允许在给定类型与模式下调用的步骤类型列表。
func (b *workflowBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if b.rt.registry == nil {
		return nil
	}
	return b.rt.registry.AllowedTypes(kind, mode)
}
