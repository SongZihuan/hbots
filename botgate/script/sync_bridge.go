package script

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// newBridge 为同步执行或前置预检创建隔离了 runner 变量与密钥作用域的 syncBridge。
func (r *Engine) newBridge(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) *syncBridge {
	runVars := value.NewRunScoped(state.Vars, nil)
	runSecrets := value.NewRunScoped(state.Secrets, initialSecrets)
	scopedState := *state
	scopedState.Vars = value.AttachSys(runVars, value.SysValues(runIDOf(state), p.Name, "", value.ActorIDFromState(ctx, state)))
	scopedState.Secrets = runSecrets
	scopedState.SetRunVar = runVars.Set
	scopedState.SetRunSecret = runSecrets.Set
	return &syncBridge{ctx: ctx, pipeline: p, state: &scopedState, runVars: runVars, runSecrets: runSecrets, registry: r.Registry, gate: r.Gate}
}

// syncBridge 实现同步执行与前置预检阶段的 common/script.HostBridge。
type syncBridge struct {
	ctx        context.Context
	pipeline   *commonpipeline.Pipeline
	state      *contract.StepState
	runVars    *value.RunScoped
	runSecrets *value.RunScoped
	registry   *Registry
	gate       commonpipeline.Gate
	stage      string
}

// UseStage 记录当前即将调用步骤的阶段名称。
func (b *syncBridge) UseStage(name string) { b.stage = name }

// runIDOf 安全提取 StepState 中的运行 ID；缺失时返回空字符串。
func runIDOf(state *contract.StepState) string {
	if state != nil && state.Run != nil {
		return state.Run.ID
	}
	return ""
}

// RunID 返回当前运行记录 ID。
func (b *syncBridge) RunID() string {
	return runIDOf(b.state)
}

// PipelineName 返回当前流水线名称。
func (b *syncBridge) PipelineName() string { return b.pipeline.Name }

// StageName 返回当前阶段名称。
func (b *syncBridge) StageName() string { return b.stage }

// PipelineKind 返回当前流水线类型。
func (b *syncBridge) PipelineKind() commonpipeline.PipelineKind { return b.pipeline.Kind }

// ExecutionMode 返回固定模式 ModeSync。
func (b *syncBridge) ExecutionMode() commonpipeline.ExecutionMode {
	return commonpipeline.ModeSync
}

// Log 输出当前流水线执行的日志消息。
func (b *syncBridge) Log(msg string) error {
	runID := b.RunID()
	if runID == "" {
		runID = "-"
	}
	log.Printf("[pipeline:%s run:%s] %s", b.pipeline.Name, runID, msg)
	return nil
}

// GetVar 读取 sys 元数据或当前运行作用域下的命名空间变量。
func (b *syncBridge) GetVar(namespace, key string) (string, error) {
	if namespace == value.SysNamespace {
		return value.LookupSys(value.SysValues(b.RunID(), b.PipelineName(), b.StageName(), value.ActorIDFromState(b.ctx, b.state)), key)
	}
	return b.runVars.Get(b.ctx, namespace, key)
}

// SetRunnerVar 写入当前运行作用域的 runner 变量。
func (b *syncBridge) SetRunnerVar(key, value string) error {
	b.runVars.Set(key, value)
	return nil
}

// CallBinding 按能力校验并派生调用预算后直接执行插件步骤。
func (b *syncBridge) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	exec, err := b.registry.GetAllowed(stepType, kind, mode)
	if err != nil {
		return nil, err
	}
	childCtx, err := callctx.Derive(b.ctx)
	if err != nil {
		return nil, err
	}
	step := contract.StepSpec{
		ID:     stepType,
		Type:   stepType,
		Config: args,
	}
	sys := value.SysValues(b.RunID(), b.PipelineName(), b.StageName(), value.ActorIDFromState(b.ctx, b.state))
	return exec.Execute(childCtx, step, value.ScopeStepState(b.state, exec, step, sys))
}

// Query 派生调用预算与调用链后经由 Gate 调用只读子查询流水线。
func (b *syncBridge) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if b.gate == nil {
		return nil, fmt.Errorf("ctx.query: gate not configured")
	}
	childCtx, err := callctx.Derive(b.ctx)
	if err != nil {
		return nil, err
	}
	childCtx = contract.ContextWithCallChain(childCtx, contract.AppendCallFrame(contract.CallChainFromContext(b.ctx), b.PipelineName(), b.state.Inputs))
	res, err := b.gate.Query(childCtx, commonpipeline.ExecuteRequest{
		PipelineName: pipelineName,
		Inputs:       inputs,
		Secrets:      secrets,
	})
	if err != nil {
		return nil, err
	}
	if res == nil || res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

// Command 派生调用预算与调用链后经由 Gate 调用子命令流水线。
func (b *syncBridge) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if b.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is only available in command pipelines")
	}
	if b.gate == nil {
		return nil, fmt.Errorf("ctx.command: gate not configured")
	}
	childCtx, err := callctx.Derive(b.ctx)
	if err != nil {
		return nil, err
	}
	childCtx = contract.ContextWithCallChain(childCtx, contract.AppendCallFrame(contract.CallChainFromContext(b.ctx), b.PipelineName(), b.state.Inputs))
	res, err := b.gate.Command(childCtx, commonpipeline.ExecuteRequest{
		PipelineName: pipelineName,
		Inputs:       inputs,
		Secrets:      secrets,
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"run_id": res.RunID,
		"status": string(res.Status),
	}
	if res.Output != nil {
		out["output"] = res.Output
	}
	return out, nil
}

// FilterRunnerSecrets 从当前运行作用域密钥快照中按白名单筛选键值对。
func (b *syncBridge) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	snap := b.runSecrets.Snapshot()
	for _, k := range keys {
		if v, ok := snap[k]; ok {
			out[k] = v
		}
	}
	return out
}

// Sleep 在同步执行桥接中拒绝休眠请求。
func (b *syncBridge) Sleep(_ time.Duration) error {
	return fmt.Errorf("ctx.sleep is only available in async pipelines")
}

// WaitEvent 在同步执行桥接中拒绝事件等待请求。
func (b *syncBridge) WaitEvent(_, _ string, _ time.Duration) (map[string]any, bool, error) {
	return nil, false, fmt.Errorf("ctx.wait_event is only available in async pipelines")
}

// ListBindingTypes 返回注册表中允许在给定类型与模式下调用的步骤类型列表。
func (b *syncBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if b.registry == nil {
		return nil
	}
	return b.registry.AllowedTypes(kind, mode)
}
