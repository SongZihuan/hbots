package script

import (
	"github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/runtime"
)

// Parser 定义将流水线脚本原文解析为 Pipeline 声明的接口。
type Parser interface {
	Parse(fileName, source string) (*pipeline.Pipeline, error)
}

// StageResult 表示执行单个脚本阶段函数的返回值摘要。
// guard 阶段填充 Allowed 与 ReturnType，由编排层执行 Fail-Closed 门禁判断与审计；
// run 阶段填充脱敏后的 Output。
type StageResult struct {
	Allowed    bool
	ReturnType string
	Output     map[string]any
}

// Engine 定义脚本引擎的语言层能力：解析脚本原文与执行单个阶段函数。
type Engine interface {
	Parser
	// RunStage 加载脚本并调用单个阶段函数，不包含阶段循环与门禁编排。
	RunStage(p *pipeline.Pipeline, stage pipeline.PipelineStage, inputs map[string]any, rt runtime.Runtime) (*StageResult, error)
}
