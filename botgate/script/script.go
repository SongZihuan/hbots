package script

import (
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
)

// Engine 实现 common/script.Engine，提供无状态的 Starlark 脚本解析与单阶段调用能力。
type Engine struct{}

var _ commonscript.Engine = (*Engine)(nil)

// NewEngine 创建 Starlark 脚本引擎实例。
func NewEngine() *Engine {
	return &Engine{}
}

// Parse 解析并校验一段 Starlark 流水线定义。
func (e *Engine) Parse(fileName, source string) (*commonpipeline.Pipeline, error) {
	return ParseStarlark(fileName, source)
}

// RunStage 加载脚本并调用单个阶段函数。
func (e *Engine) RunStage(p *commonpipeline.Pipeline, stage commonpipeline.PipelineStage, inputs map[string]any, rt commonruntime.Runtime) (*commonscript.StageResult, error) {
	return RunStarlarkStage(p, stage, inputs, rt)
}
