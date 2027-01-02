package script

import (
	"context"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/contract"
)

// Engine 实现 common/script.Engine，负责 Starlark 脚本解析、整段/分段执行、同步内联执行与前置门禁预检。
type Engine struct {
	Registry *Registry
	Gate     commonpipeline.Gate
}

var _ commonscript.Engine = (*Engine)(nil)

// NewEngine 创建绑定指定步骤注册表的 Starlark 脚本引擎。
func NewEngine(registry *Registry) *Engine {
	return &Engine{Registry: registry}
}

// SetGate 绑定同步流水线内 ctx.query 与 ctx.command 调用的 Gate。
func (r *Engine) SetGate(g commonpipeline.Gate) {
	r.Gate = g
}

// Parse 解析并校验一段 Starlark 流水线定义。
func (r *Engine) Parse(fileName, source string) (*commonpipeline.Pipeline, error) {
	return ParseStarlark(fileName, source)
}

// Run 按源码顺序执行流水线的全部阶段。
func (r *Engine) Run(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge) (map[string]any, error) {
	return RunStarlark(p, inputs, bridge)
}

// RunStages 按顺序执行流水线的 [startIdx, endIdx) 阶段区间。
func (r *Engine) RunStages(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge, startIdx, endIdx int) (map[string]any, error) {
	return RunStarlarkStages(p, inputs, bridge, startIdx, endIdx)
}

// RunSync 在当前 goroutine 内联执行同步流水线。
func (r *Engine) RunSync(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (map[string]any, error) {
	return RunStarlark(p, state.Inputs, r.newBridge(ctx, p, state, initialSecrets))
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
	bridge := r.newBridge(ctx, p, state, initialSecrets)
	if _, err := RunStarlarkStages(p, state.Inputs, bridge, 0, guardCount); err != nil {
		return nil, err
	}
	return &commonscript.PreFlightResult{
		NextStage:  guardCount,
		RunVars:    bridge.runVars.Snapshot(),
		RunSecrets: bridge.runSecrets.Snapshot(),
	}, nil
}
