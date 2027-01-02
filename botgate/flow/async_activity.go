package flow

import (
	"context"
	"log"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/contract"
)

// --- 确定性工作流 Activity（统一委托给 runtime.Factory） ---

// logIn 是日志输出 Activity 的输入载荷。
type logIn struct {
	PipelineName string `json:"pipeline_name"`
	RunID        string `json:"run_id"`
	Message      string `json:"message"`
}

// actLog 在确定性 Activity 中委托运行时输出流水线日志。
func (e *Engine) actLog(_ context.Context, in logIn) (bool, error) {
	return true, e.runtime.Log(in.PipelineName, in.RunID, in.Message)
}

// getVarIn 是变量读取 Activity 的输入载荷。
type getVarIn struct {
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
}

// actGetVar 在确定性 Activity 中委托运行时读取外部变量。
func (e *Engine) actGetVar(ctx context.Context, in getVarIn) (string, error) {
	return e.runtime.GetVar(ctx, in.Namespace, in.Key)
}

// registerEventWatchIn 是注册事件监听 Activity 的输入载荷。
type registerEventWatchIn struct {
	RunID     string `json:"run_id"`
	EventName string `json:"event_name"`
	MatchKey  string `json:"match_key"`
}

// actRegisterEventWatch 写入 event_watches 监听记录并将运行状态置为 waiting。
func (e *Engine) actRegisterEventWatch(ctx context.Context, in registerEventWatchIn) (bool, error) {
	if err := e.registerEventWatch(ctx, in.RunID, in.EventName, in.MatchKey); err != nil {
		return false, err
	}
	_ = e.store.UpdateRunStatus(ctx, in.RunID, commonpipeline.RunWaiting, "")
	return true, nil
}

// actClearEventWatch 删除指定运行的 event_watches 监听记录。
func (e *Engine) actClearEventWatch(ctx context.Context, runID string) (bool, error) {
	return true, e.deleteEventWatch(ctx, runID)
}

// updateRunStatusIn 是更新运行状态 Activity 的输入载荷。
type updateRunStatusIn struct {
	RunID  string                   `json:"run_id"`
	Status commonpipeline.RunStatus `json:"status"`
	ErrMsg string                   `json:"err_msg"`
}

// actUpdateRunStatus 将运行记录状态与错误信息持久化到存储层。
func (e *Engine) actUpdateRunStatus(ctx context.Context, in updateRunStatusIn) (bool, error) {
	return true, e.store.UpdateRunStatus(ctx, in.RunID, in.Status, in.ErrMsg)
}

// execStepIn 是执行插件步骤 Activity 的输入载荷。
type execStepIn struct {
	RunID        string                       `json:"run_id"`
	PipelineName string                       `json:"pipeline_name"`
	ActorID      string                       `json:"actor_id,omitempty"`
	Kind         commonpipeline.PipelineKind  `json:"kind"`
	Mode         commonpipeline.ExecutionMode `json:"mode"`
	Inputs       exactJSONMap                 `json:"inputs"`
	Budget       *callctx.Snapshot            `json:"budget,omitempty"`
	CallChain    []contract.CallFrame         `json:"call_chain,omitempty"`
	RunVars      map[string]string            `json:"run_vars,omitempty"`
	RunSecrets   map[string]string            `json:"run_secrets,omitempty"`
	Stage        string                       `json:"stage,omitempty"`
	Step         contract.StepSpec            `json:"step"`
}

// execStepOut 是执行插件步骤 Activity 的输出结果及作用域变量增量。
type execStepOut struct {
	Output          map[string]any    `json:"output,omitempty"`
	RunVarsDelta    map[string]string `json:"run_vars_delta,omitempty"`
	RunSecretsDelta map[string]string `json:"run_secrets_delta,omitempty"`
}

// actExecuteStep 在确定性 Activity 中委托 runtime.Factory 按最小权限作用域执行单个插件步骤。
func (e *Engine) actExecuteStep(ctx context.Context, in execStepIn) (execStepOut, error) {
	kind := in.Kind
	if kind == "" {
		kind = commonpipeline.KindCommand
	}
	mode := in.Mode
	if mode == "" {
		mode = commonpipeline.ModeAsync
	}
	res, err := e.runtime.ExecuteStep(ctx, commonruntime.StepCall{
		RunID:        in.RunID,
		PipelineName: in.PipelineName,
		ActorID:      in.ActorID,
		Kind:         kind,
		Mode:         mode,
		Inputs:       map[string]any(in.Inputs),
		Budget:       in.Budget,
		CallChain:    in.CallChain,
		RunVars:      in.RunVars,
		RunSecrets:   in.RunSecrets,
		Stage:        in.Stage,
		Step:         in.Step,
	})
	if err != nil {
		log.Printf("[flow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}
	return execStepOut{
		Output:          res.Output,
		RunVarsDelta:    res.RunVarsDelta,
		RunSecretsDelta: res.RunSecretsDelta,
	}, nil
}

// subPipelineIn 是子流水线调用 Activity 的输入载荷。
type subPipelineIn struct {
	PipelineName string               `json:"pipeline_name"`
	Inputs       exactJSONMap         `json:"inputs"`
	Secrets      map[string]string    `json:"secrets,omitempty"`
	Budget       *callctx.Snapshot    `json:"budget,omitempty"`
	CallChain    []contract.CallFrame `json:"call_chain,omitempty"`
}

// actQueryPipeline 在确定性 Activity 中委托 runtime.Factory 调用只读子查询流水线。
func (e *Engine) actQueryPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	return e.runtime.ExecuteQuery(ctx, commonruntime.SubPipelineCall{
		PipelineName: in.PipelineName,
		Inputs:       map[string]any(in.Inputs),
		Secrets:      in.Secrets,
		Budget:       in.Budget,
		CallChain:    in.CallChain,
	})
}

// actCommandPipeline 在确定性 Activity 中委托 runtime.Factory 调用子命令流水线。
func (e *Engine) actCommandPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	return e.runtime.ExecuteCommand(ctx, commonruntime.SubPipelineCall{
		PipelineName: in.PipelineName,
		Inputs:       map[string]any(in.Inputs),
		Secrets:      in.Secrets,
		Budget:       in.Budget,
		CallChain:    in.CallChain,
	})
}
