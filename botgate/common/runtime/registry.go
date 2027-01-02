package runtime

import (
	"github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

// StepRegistry 定义按流水线类型与执行模式查询已注册步骤执行器的只读接口。
type StepRegistry interface {
	// GetAllowed 在步骤能力允许运行于指定 (kind, mode) 流水线时返回对应执行器。
	GetAllowed(stepType string, kind pipeline.PipelineKind, mode pipeline.ExecutionMode) (contract.StepExecutor, error)
	// AllowedTypes 按字典序返回允许运行于指定 (kind, mode) 流水线的全部步骤类型。
	AllowedTypes(kind pipeline.PipelineKind, mode pipeline.ExecutionMode) []string
}
