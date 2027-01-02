package script

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/contract"
)

// Parser 定义将流水线脚本原文解析为 Pipeline 声明的接口。
type Parser interface {
	Parse(fileName, source string) (*pipeline.Pipeline, error)
}

// PreFlightResult 携带前置 guard_* 阶段执行产出的 runner 变量与密钥，
// 以便在启动持久化异步工作流时原样传入运行时。
type PreFlightResult struct {
	NextStage  int
	RunVars    map[string]string
	RunSecrets map[string]string
}

// Engine 定义脚本引擎的统一能力：解析脚本原文、整段执行、分段执行、同步内联执行及前置门禁预检。
type Engine interface {
	Parser
	// Run 按源码顺序执行流水线的全部阶段。
	Run(p *pipeline.Pipeline, inputs map[string]any, rt runtime.Runtime) (map[string]any, error)
	// RunStages 按顺序执行流水线的 [startIdx, endIdx) 阶段区间。
	RunStages(p *pipeline.Pipeline, inputs map[string]any, rt runtime.Runtime, startIdx, endIdx int) (map[string]any, error)
	// RunSync 在当前 goroutine 内联执行同步流水线。
	RunSync(ctx context.Context, p *pipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (map[string]any, error)
	// RunPreFlightGuards 在启动异步流水线前同步执行开头连续的 guard_* 阶段。
	RunPreFlightGuards(ctx context.Context, p *pipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (*PreFlightResult, error)
}
