package script

import (
	"context"
	"fmt"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// Engine 实现 common/script.Engine，负责 Starlark 脚本解析、整段/分段执行、同步内联执行与前置门禁预检。
type Engine struct {
	Runtime commonruntime.Factory
}

var _ commonscript.Engine = (*Engine)(nil)

// NewEngine 创建绑定指定运行时工厂的 Starlark 脚本引擎。
func NewEngine(rt commonruntime.Factory) *Engine {
	return &Engine{Runtime: rt}
}

// Parse 解析并校验一段 Starlark 流水线定义。
func (r *Engine) Parse(fileName, source string) (*commonpipeline.Pipeline, error) {
	return ParseStarlark(fileName, source)
}

// Run 按源码顺序执行流水线的全部阶段。
func (r *Engine) Run(p *commonpipeline.Pipeline, inputs map[string]any, rt commonruntime.Runtime) (map[string]any, error) {
	stages := resolveStages(p)
	return r.RunStages(p, inputs, rt, 0, len(stages))
}

// RunStages 按顺序执行流水线的 [startIdx, endIdx) 阶段区间。
func (r *Engine) RunStages(p *commonpipeline.Pipeline, inputs map[string]any, rt commonruntime.Runtime, startIdx, endIdx int) (map[string]any, error) {
	return runStarlarkStagesWithFactory(p, inputs, rt, r.Runtime, startIdx, endIdx)
}

// newSyncSession 为同步执行或前置预检创建注入了拒绝等待钩子的运行时会话。
func (r *Engine) newSyncSession(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (commonruntime.Session, error) {
	if r.Runtime == nil {
		return nil, fmt.Errorf("script runtime factory not configured")
	}
	var runID string
	if state != nil && state.Run != nil {
		runID = state.Run.ID
	}
	return r.Runtime.NewSession(ctx, commonruntime.SessionOptions{
		RunID:          runID,
		Pipeline:       p,
		Mode:           commonpipeline.ModeSync,
		ActorID:        value.ActorIDFromState(ctx, state),
		Inputs:         state.Inputs,
		InitialSecrets: initialSecrets,
		Hooks: commonruntime.Hooks{
			Sleep: func(_ time.Duration) error {
				return fmt.Errorf("ctx.sleep is only available in async pipelines")
			},
			WaitEvent: func(_, _ string, _ time.Duration) (map[string]any, bool, error) {
				return nil, false, fmt.Errorf("ctx.wait_event is only available in async pipelines")
			},
		},
	}), nil
}

// RunSync 在当前 goroutine 内联执行同步流水线。
func (r *Engine) RunSync(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (map[string]any, error) {
	sess, err := r.newSyncSession(ctx, p, state, initialSecrets)
	if err != nil {
		return nil, err
	}
	return r.Run(p, state.Inputs, sess)
}

// RunPreFlightGuards 在启动异步流水线前同步执行开头连续的 guard_* 阶段，
// 返回下一阶段索引以及预检期间写入的 vars.runner / secrets.runner 快照。
func (r *Engine) RunPreFlightGuards(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (*commonscript.PreFlightResult, error) {
	guardCount := LeadingGuardCount(p)
	if guardCount == 0 {
		return &commonscript.PreFlightResult{
			NextStage:  0,
			RunSecrets: initialSecrets,
		}, nil
	}
	sess, err := r.newSyncSession(ctx, p, state, initialSecrets)
	if err != nil {
		return nil, err
	}
	if _, err := r.RunStages(p, state.Inputs, sess, 0, guardCount); err != nil {
		return nil, err
	}
	return &commonscript.PreFlightResult{
		NextStage:  guardCount,
		RunVars:    sess.RunVarsSnapshot(),
		RunSecrets: sess.RunSecretsSnapshot(),
	}, nil
}
