package runtime

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// Deps 汇总构造运行时 Factory 所需的依赖。
type Deps struct {
	Vars     contract.ValueResolver
	Secrets  contract.ValueResolver
	Registry commonruntime.StepRegistry
	Gate     commonpipeline.Gate
}

// Factory 实现 common/runtime.Factory，为同步与异步编排提供统一的运行时能力。
type Factory struct {
	vars     contract.ValueResolver
	secrets  contract.ValueResolver
	registry commonruntime.StepRegistry

	gateMu sync.RWMutex
	gate   commonpipeline.Gate
}

var _ commonruntime.Factory = (*Factory)(nil)

// NewFactory 根据依赖创建运行时工厂。
func NewFactory(deps Deps) *Factory {
	return &Factory{
		vars:     deps.Vars,
		secrets:  deps.Secrets,
		registry: deps.Registry,
		gate:     deps.Gate,
	}
}

// SetGate 并发安全地绑定或替换子流水线调用使用的 Gate。
func (f *Factory) SetGate(g commonpipeline.Gate) {
	f.gateMu.Lock()
	f.gate = g
	f.gateMu.Unlock()
}

// currentGate 并发安全地读取当前绑定的 Gate。
func (f *Factory) currentGate() commonpipeline.Gate {
	f.gateMu.RLock()
	g := f.gate
	f.gateMu.RUnlock()
	return g
}

// NewSession 创建一次流水线执行期间可复用的运行时会话。
func (f *Factory) NewSession(ctx context.Context, opts commonruntime.SessionOptions) commonruntime.Session {
	return newSession(ctx, f, opts)
}

// ForStage 为单个阶段包装 Runtime，在门禁阶段强制收紧为只读同步模式并暴露 sys.stage。
func (f *Factory) ForStage(parent commonruntime.Runtime, stageName string, isGuard bool) commonruntime.Runtime {
	return ForStage(parent, stageName, isGuard)
}

// Log 输出一条带流水线与运行 ID 前缀的日志消息。
func (f *Factory) Log(pipelineName, runID, msg string) error {
	if runID == "" {
		runID = "-"
	}
	log.Printf("[pipeline:%s run:%s] %s", pipelineName, runID, msg)
	return nil
}

// GetVar 从外部变量解析器读取指定命名空间的键值。
func (f *Factory) GetVar(ctx context.Context, namespace, key string) (string, error) {
	if f.vars == nil {
		return "", fmt.Errorf("var provider not configured")
	}
	return f.vars.Get(ctx, namespace, key)
}

// ExecuteStep 恢复预算与调用链快照后，按最小权限作用域执行单个插件步骤。
func (f *Factory) ExecuteStep(ctx context.Context, call commonruntime.StepCall) (commonruntime.StepResult, error) {
	if call.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(call.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, call.CallChain)
	return f.executeStepWithContext(ctx, call)
}

// executeStepWithContext 使用当前 ctx 上既有的调用预算与调用链执行单个插件步骤。
func (f *Factory) executeStepWithContext(ctx context.Context, call commonruntime.StepCall) (commonruntime.StepResult, error) {
	if f.registry == nil {
		return commonruntime.StepResult{}, fmt.Errorf("step registry not configured")
	}
	exec, err := f.registry.GetAllowed(call.Step.Type, call.Kind, call.Mode)
	if err != nil {
		return commonruntime.StepResult{}, err
	}

	runVars := value.NewRunScoped(f.vars, call.RunVars)
	runSecrets := value.NewRunScoped(f.secrets, call.RunSecrets)
	var varsDelta, secretsDelta map[string]string

	actorID := call.ActorID
	if actorID == "" {
		actorID = call.RunVars["actor_id"]
	}
	sys := value.SysValues(call.RunID, call.PipelineName, call.Stage, actorID)

	var runMeta *contract.RunMeta
	if call.RunID != "" {
		runMeta = &contract.RunMeta{
			ID:           call.RunID,
			PipelineName: call.PipelineName,
			ActorID:      actorID,
			Inputs:       call.Inputs,
		}
	}

	state := &contract.StepState{
		Run:     runMeta,
		Inputs:  call.Inputs,
		Vars:    value.AttachSys(runVars, sys),
		Secrets: runSecrets,
		SetRunVar: func(k, v string) {
			runVars.Set(k, v)
			if varsDelta == nil {
				varsDelta = map[string]string{}
			}
			varsDelta[k] = v
		},
		SetRunSecret: func(k, v string) {
			runSecrets.Set(k, v)
			if secretsDelta == nil {
				secretsDelta = map[string]string{}
			}
			secretsDelta[k] = v
		},
	}

	out, err := exec.Execute(ctx, call.Step, value.ScopeStepState(state, exec, call.Step, sys))
	if err != nil {
		return commonruntime.StepResult{}, err
	}
	return commonruntime.StepResult{
		Output:          out,
		RunVarsDelta:    varsDelta,
		RunSecretsDelta: secretsDelta,
	}, nil
}

// ExecuteQuery 恢复预算与调用链快照后经由 Gate 调用只读子查询流水线。
func (f *Factory) ExecuteQuery(ctx context.Context, call commonruntime.SubPipelineCall) (map[string]any, error) {
	if call.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(call.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, call.CallChain)
	return f.executeQueryWithContext(ctx, call)
}

// executeQueryWithContext 使用当前 ctx 上既有的调用预算与调用链调用只读子查询流水线。
func (f *Factory) executeQueryWithContext(ctx context.Context, call commonruntime.SubPipelineCall) (map[string]any, error) {
	gate := f.currentGate()
	if gate == nil {
		return nil, fmt.Errorf("ctx.query: gate not configured")
	}
	res, err := gate.Query(ctx, commonpipeline.ExecuteRequest{
		PipelineName: call.PipelineName,
		Inputs:       call.Inputs,
		Secrets:      call.Secrets,
	})
	if err != nil {
		return nil, err
	}
	if res == nil || res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

// ExecuteCommand 恢复预算与调用链快照后经由 Gate 调用子命令流水线。
func (f *Factory) ExecuteCommand(ctx context.Context, call commonruntime.SubPipelineCall) (map[string]any, error) {
	if call.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(call.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, call.CallChain)
	return f.executeCommandWithContext(ctx, call)
}

// executeCommandWithContext 使用当前 ctx 上既有的调用预算与调用链调用子命令流水线。
func (f *Factory) executeCommandWithContext(ctx context.Context, call commonruntime.SubPipelineCall) (map[string]any, error) {
	gate := f.currentGate()
	if gate == nil {
		return nil, fmt.Errorf("ctx.command: gate not configured")
	}
	res, err := gate.Command(ctx, commonpipeline.ExecuteRequest{
		PipelineName: call.PipelineName,
		Inputs:       call.Inputs,
		Secrets:      call.Secrets,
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
