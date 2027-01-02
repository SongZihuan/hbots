package flow

import (
	"context"
	"fmt"
	"time"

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
		StepOut: make(map[string]map[string]any),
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
		StepOut: make(map[string]map[string]any),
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

// runInline 在当前 goroutine 内联执行 Starlark 脚本流水线。
func (e *Engine) runInline(ctx context.Context, pipe *commonpipeline.Pipeline, state *contract.StepState, secrets map[string]string) (map[string]any, error) {
	if pipe.Script == "" {
		return nil, fmt.Errorf("pipeline %q has empty script", pipe.Name)
	}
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
