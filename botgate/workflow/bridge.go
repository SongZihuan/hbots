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
