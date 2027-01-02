package flow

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

// syncWaitHooks 返回同步执行路径使用的等待钩子，明确拒绝 Sleep 与 WaitEvent。
func syncWaitHooks() commonruntime.Hooks {
	return commonruntime.Hooks{
		Sleep: func(_ time.Duration) error {
			return fmt.Errorf("ctx.sleep is only available in async pipelines")
		},
		WaitEvent: func(_, _ string, _ time.Duration) (map[string]any, bool, error) {
			return nil, false, fmt.Errorf("ctx.wait_event is only available in async pipelines")
		},
	}
}

// runSyncQuery 同步执行无状态只读查询型流水线，不创建运行记录。
func (e *Engine) runSyncQuery(ctx context.Context, pipe *commonpipeline.Pipeline, inputs map[string]any, secrets map[string]string) (*commonpipeline.ExecuteResult, error) {
	state := &contract.StepState{
		Inputs:  inputs,
		StepOut: make(map[string]map[string]any, len(pipe.Steps)),
		Vars:    value.AttachSys(e.vars, value.SysValues("", pipe.Name, "", "")),
		Secrets: e.secrets,
	}
	out, err := e.runInline(ctx, pipe, state, secrets)
	if err != nil {
		return nil, err
	}
	return &commonpipeline.ExecuteResult{
		Status: commonpipeline.RunCompleted,
		Output: out,
	}, nil
}

// executeSyncCommand 内联执行同步命令型流水线并回写运行状态。
func (e *Engine) executeSyncCommand(ctx context.Context, pipe *commonpipeline.Pipeline, run *commonpipeline.Run, secrets map[string]string) (*commonpipeline.ExecuteResult, error) {
	if err := e.store.UpdateRunStatus(ctx, run.ID, commonpipeline.RunRunning, ""); err != nil {
		return nil, err
	}

	state := &contract.StepState{
		Run:     runMeta(run),
		Inputs:  run.Inputs,
		StepOut: make(map[string]map[string]any, len(pipe.Steps)),
		Vars:    value.AttachSys(e.vars, value.SysValues(run.ID, pipe.Name, "", run.ActorID)),
		Secrets: e.secrets,
	}

	out, err := e.runInline(ctx, pipe, state, secrets)
	if err != nil {
		_ = e.store.UpdateRunStatus(ctx, run.ID, commonpipeline.RunFailed, err.Error())
		return nil, err
	}

	if err := e.store.UpdateRunStatus(ctx, run.ID, commonpipeline.RunCompleted, ""); err != nil {
		return nil, err
	}

	return &commonpipeline.ExecuteResult{
		RunID:  run.ID,
		Status: commonpipeline.RunCompleted,
		Output: out,
	}, nil
}

// runInline 在当前 goroutine 内联执行 Starlark 脚本或内置步骤型流水线。
func (e *Engine) runInline(ctx context.Context, pipe *commonpipeline.Pipeline, state *contract.StepState, secrets map[string]string) (map[string]any, error) {
	if pipe.Script != "" {
		var runID string
		if state != nil && state.Run != nil {
			runID = state.Run.ID
		}
		sess := e.runtime.NewSession(ctx, commonruntime.SessionOptions{
			RunID:          runID,
			Pipeline:       pipe,
			Mode:           commonpipeline.ModeSync,
			ActorID:        value.ActorIDFromState(ctx, state),
			Inputs:         state.Inputs,
			InitialSecrets: secrets,
			Hooks:          syncWaitHooks(),
		})
		return e.runStages(pipe, state.Inputs, sess, 0, len(pipe.EffectiveStages()))
	}

	if e.registry == nil {
		return nil, fmt.Errorf("step registry not configured")
	}
	// 内置步骤型流水线同样通过 runner 命名空间接收传入的密钥。
	if len(secrets) > 0 {
		state.Secrets = &inlineSecretResolver{local: secrets, fallback: state.Secrets}
	}

	var lastOut map[string]any
	for _, step := range pipe.Steps {
		exec, err := e.registry.GetAllowed(step.Type, pipe.Kind, pipe.Mode)
		if err != nil {
			return nil, err
		}
		stepCtx, err := callctx.Derive(ctx)
		if err != nil {
			return nil, err
		}
		sys := value.SysFromState(stepCtx, state, pipe.Name, "")
		out, err := exec.Execute(stepCtx, step, value.ScopeStepState(state, exec, step, sys))
		if err != nil {
			return nil, err
		}
		state.StepOut[step.ID] = out
		lastOut = out
	}
	return lastOut, nil
}

// inlineSecretResolver 为内联步骤流水线提供 runner 作用域密钥覆盖与回退查询。
type inlineSecretResolver struct {
	local    map[string]string
	fallback contract.ValueResolver
}

// Get 对 runner 命名空间从本地映射取值，其余命名空间委托给 fallback。
func (r *inlineSecretResolver) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == value.RunNamespace {
		if v, ok := r.local[key]; ok {
			return v, nil
		}
		return "", fmt.Errorf("runner secret %q not set", key)
	}
	if r.fallback == nil {
		return "", fmt.Errorf("secret provider not configured for namespace %q", namespace)
	}
	return r.fallback.Get(ctx, namespace, key)
}

// runMeta 将持久化运行记录转换为契约层的只读运行元数据。
func runMeta(r *commonpipeline.Run) *contract.RunMeta {
	if r == nil {
		return nil
	}
	return &contract.RunMeta{
		ID:           r.ID,
		PipelineName: r.PipelineName,
		ActorID:      r.ActorID,
		Inputs:       r.Inputs,
	}
}
