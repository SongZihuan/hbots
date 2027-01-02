package runtime

import (
	"context"
	"fmt"
	"time"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// Session 实现 common/runtime.Session，供同步内联执行、前置预检与异步持久化工作流共用。
type Session struct {
	ctx        context.Context
	factory    *Factory
	runID      string
	pipeline   *commonpipeline.Pipeline
	mode       commonpipeline.ExecutionMode
	actorID    string
	inputs     map[string]any
	budget     *callctx.Budget
	callChain  []contract.CallFrame
	runVars    *value.RunScoped
	runSecrets *value.RunScoped
	hooks      commonruntime.Hooks
	stage      string
}

var _ commonruntime.Session = (*Session)(nil)

// newSession 根据会话选项构建隔离了 runner 变量与密钥作用域的 Session。
func newSession(ctx context.Context, factory *Factory, opts commonruntime.SessionOptions) *Session {
	if ctx == nil {
		ctx = context.Background()
	}
	pipe := opts.Pipeline
	mode := opts.Mode
	if mode == "" && pipe != nil {
		mode = pipe.Mode
	}
	if mode == "" {
		mode = commonpipeline.ModeSync
	}

	var budget *callctx.Budget
	if opts.Budget != nil {
		budget = callctx.FromSnapshot(opts.Budget)
	} else {
		budget = callctx.FromContext(ctx)
	}

	callChain := opts.CallChain
	if callChain == nil {
		callChain = contract.CallChainFromContext(ctx)
	}

	return &Session{
		ctx:        ctx,
		factory:    factory,
		runID:      opts.RunID,
		pipeline:   pipe,
		mode:       mode,
		actorID:    opts.ActorID,
		inputs:     opts.Inputs,
		budget:     budget,
		callChain:  callChain,
		runVars:    value.NewRunScoped(factory.vars, opts.InitialVars),
		runSecrets: value.NewRunScoped(factory.secrets, opts.InitialSecrets),
		hooks:      opts.Hooks,
	}
}

// UseStage 记录当前即将调用步骤的阶段名称。
func (s *Session) UseStage(name string) { s.stage = name }

// RunID 返回当前运行实例 ID；无状态查询时为空字符串。
func (s *Session) RunID() string { return s.runID }

// PipelineName 返回当前流水线名称。
func (s *Session) PipelineName() string {
	if s.pipeline == nil {
		return ""
	}
	return s.pipeline.Name
}

// StageName 返回当前正在执行的阶段名称。
func (s *Session) StageName() string { return s.stage }

// PipelineKind 返回当前流水线类型，缺省为 KindCommand。
func (s *Session) PipelineKind() commonpipeline.PipelineKind {
	if s.pipeline != nil && s.pipeline.Kind != "" {
		return s.pipeline.Kind
	}
	return commonpipeline.KindCommand
}

// ExecutionMode 返回当前会话的执行模式。
func (s *Session) ExecutionMode() commonpipeline.ExecutionMode { return s.mode }

// RunVarsSnapshot 返回当前运行作用域 runner 变量的快照拷贝。
func (s *Session) RunVarsSnapshot() map[string]string { return s.runVars.Snapshot() }

// RunSecretsSnapshot 返回当前运行作用域 runner 密钥的快照拷贝。
func (s *Session) RunSecretsSnapshot() map[string]string { return s.runSecrets.Snapshot() }

// currentActorID 返回当前运行的 actor_id，优先取显式 ActorID，其次读取 vars.runner["actor_id"]。
func (s *Session) currentActorID() string {
	if s.actorID != "" {
		return s.actorID
	}
	if actor, err := s.runVars.Get(s.ctx, value.RunNamespace, "actor_id"); err == nil {
		return actor
	}
	return ""
}

// deriveChildBudget 从会话预算派生子预算，并返回挂好子预算的 context。
func (s *Session) deriveChildBudget() (context.Context, *callctx.Snapshot, error) {
	if s.budget == nil {
		return s.ctx, nil, nil
	}
	child, err := s.budget.Derive()
	if err != nil {
		return nil, nil, err
	}
	return callctx.WithBudget(s.ctx, child), child.Snapshot(), nil
}

// Log 输出日志消息；若编排方注入了 Hooks.Log 则优先委托给钩子。
func (s *Session) Log(msg string) error {
	if s.hooks.Log != nil {
		return s.hooks.Log(s.PipelineName(), s.runID, msg)
	}
	return s.factory.Log(s.PipelineName(), s.runID, msg)
}

// GetVar 读取 sys 元数据、runner 本地作用域变量或通过钩子/解析器读取外部变量。
func (s *Session) GetVar(namespace, key string) (string, error) {
	if namespace == value.SysNamespace {
		return value.LookupSys(value.SysValues(s.runID, s.PipelineName(), s.stage, s.currentActorID()), key)
	}
	if namespace == value.RunNamespace {
		return s.runVars.Get(s.ctx, namespace, key)
	}
	if s.hooks.GetVar != nil {
		return s.hooks.GetVar(namespace, key)
	}
	return s.factory.GetVar(s.ctx, namespace, key)
}

// SetRunnerVar 写入当前运行作用域的 runner 变量。
func (s *Session) SetRunnerVar(key, val string) error {
	s.runVars.Set(key, val)
	return nil
}

// CallBinding 派生调用预算后执行插件步骤，并将步骤产出的 runner 变量与密钥增量合并回会话。
func (s *Session) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	childCtx, childBudget, err := s.deriveChildBudget()
	if err != nil {
		return nil, err
	}
	call := commonruntime.StepCall{
		RunID:        s.runID,
		PipelineName: s.PipelineName(),
		ActorID:      s.currentActorID(),
		Kind:         kind,
		Mode:         mode,
		Inputs:       s.inputs,
		Budget:       childBudget,
		CallChain:    s.callChain,
		RunVars:      s.runVars.Snapshot(),
		RunSecrets:   s.runSecrets.Snapshot(),
		Stage:        s.stage,
		Step: contract.StepSpec{
			ID:     stepType,
			Type:   stepType,
			Config: args,
		},
	}

	var res commonruntime.StepResult
	if s.hooks.ExecuteStep != nil {
		res, err = s.hooks.ExecuteStep(call)
	} else {
		childCtx = contract.ContextWithCallChain(childCtx, s.callChain)
		res, err = s.factory.executeStepWithContext(childCtx, call)
	}
	if err != nil {
		return nil, err
	}
	for k, v := range res.RunVarsDelta {
		s.runVars.Set(k, v)
	}
	for k, v := range res.RunSecretsDelta {
		s.runSecrets.Set(k, v)
	}
	return res.Output, nil
}

// Query 派生调用预算与调用链后调用只读子查询流水线。
func (s *Session) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	childCtx, childBudget, err := s.deriveChildBudget()
	if err != nil {
		return nil, err
	}
	childChain := contract.AppendCallFrame(s.callChain, s.PipelineName(), s.inputs)
	call := commonruntime.SubPipelineCall{
		PipelineName: pipelineName,
		Inputs:       inputs,
		Secrets:      secrets,
		Budget:       childBudget,
		CallChain:    childChain,
	}
	if s.hooks.QueryPipeline != nil {
		return s.hooks.QueryPipeline(call)
	}
	childCtx = contract.ContextWithCallChain(childCtx, childChain)
	return s.factory.executeQueryWithContext(childCtx, call)
}

// Command 派生调用预算与调用链后调用子命令流水线。
func (s *Session) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if s.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is only available in command pipelines")
	}
	childCtx, childBudget, err := s.deriveChildBudget()
	if err != nil {
		return nil, err
	}
	childChain := contract.AppendCallFrame(s.callChain, s.PipelineName(), s.inputs)
	call := commonruntime.SubPipelineCall{
		PipelineName: pipelineName,
		Inputs:       inputs,
		Secrets:      secrets,
		Budget:       childBudget,
		CallChain:    childChain,
	}
	if s.hooks.CommandPipeline != nil {
		return s.hooks.CommandPipeline(call)
	}
	childCtx = contract.ContextWithCallChain(childCtx, childChain)
	return s.factory.executeCommandWithContext(childCtx, call)
}

// FilterRunnerSecrets 从当前运行作用域密钥快照中按白名单筛选键值对。
func (s *Session) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	snap := s.runSecrets.Snapshot()
	for _, k := range keys {
		if v, ok := snap[k]; ok {
			out[k] = v
		}
	}
	return out
}

// Sleep 委托给编排方注入的 Hooks.Sleep；未注入时返回错误。
func (s *Session) Sleep(d time.Duration) error {
	if s.hooks.Sleep == nil {
		return fmt.Errorf("ctx.sleep is only available in async pipelines")
	}
	return s.hooks.Sleep(d)
}

// WaitEvent 委托给编排方注入的 Hooks.WaitEvent；未注入时返回错误。
func (s *Session) WaitEvent(event, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
	if s.hooks.WaitEvent == nil {
		return nil, false, fmt.Errorf("ctx.wait_event is only available in async pipelines")
	}
	return s.hooks.WaitEvent(event, matchKey, timeout)
}

// ListBindingTypes 返回注册表中允许在给定类型与模式下调用的步骤类型列表。
func (s *Session) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if s.factory.registry == nil {
		return nil
	}
	return s.factory.registry.AllowedTypes(kind, mode)
}
