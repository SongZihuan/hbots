package script

import (
	"time"

	"github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// HostBridge 将确定性脚本执行连接到同步内联运行器或持久化工作流运行时。
type HostBridge interface {
	RunID() string
	PipelineName() string
	StageName() string
	PipelineKind() pipeline.PipelineKind
	ExecutionMode() pipeline.ExecutionMode
	Log(msg string) error
	GetVar(namespace, key string) (string, error)
	SetRunnerVar(key, value string) error
	CallBinding(stepType string, args map[string]any, kind pipeline.PipelineKind, mode pipeline.ExecutionMode) (map[string]any, error)
	Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error)
	Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error)
	FilterRunnerSecrets(keys []string) map[string]string
	Sleep(d time.Duration) error
	WaitEvent(event, matchKey string, timeout time.Duration) (map[string]any, bool, error)
	ListBindingTypes(kind pipeline.PipelineKind, mode pipeline.ExecutionMode) []string
}

// StageAware 允许 HostBridge 记录当前正在执行的脚本阶段名称，供步骤读取 sys.stage。
type StageAware interface {
	UseStage(name string)
}
