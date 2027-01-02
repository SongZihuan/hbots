package runtime

import (
	"fmt"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/common/value"
)

// ForStage 为单个阶段包装 Runtime，在 guard 阶段强制收紧为只读同步模式并通过 sys.stage 暴露当前阶段名。
func ForStage(parent commonruntime.Runtime, stageName string, isGuard bool) commonruntime.Runtime {
	return &stageRuntime{
		parent:    parent,
		stageName: stageName,
		isGuard:   isGuard,
	}
}

// stageRuntime 为单个阶段包装 Runtime，实施门禁只读同步限制并注入当前阶段名。
type stageRuntime struct {
	parent    commonruntime.Runtime
	stageName string
	isGuard   bool
}

var _ commonruntime.Runtime = (*stageRuntime)(nil)

// RunID 返回当前运行实例 ID。
func (s *stageRuntime) RunID() string { return s.parent.RunID() }

// PipelineName 返回当前流水线名称。
func (s *stageRuntime) PipelineName() string { return s.parent.PipelineName() }

// StageName 返回当前正在执行的阶段名称。
func (s *stageRuntime) StageName() string { return s.stageName }

// PipelineKind 返回当前阶段生效的流水线类型；guard 阶段强制为只读 query。
func (s *stageRuntime) PipelineKind() commonpipeline.PipelineKind {
	if s.isGuard {
		return commonpipeline.KindQuery
	}
	return s.parent.PipelineKind()
}

// ExecutionMode 返回当前阶段生效的执行模式；guard 阶段强制为同步 sync。
func (s *stageRuntime) ExecutionMode() commonpipeline.ExecutionMode {
	if s.isGuard {
		return commonpipeline.ModeSync
	}
	return s.parent.ExecutionMode()
}

// Log 输出当前阶段的日志消息。
func (s *stageRuntime) Log(msg string) error { return s.parent.Log(msg) }

// GetVar 读取命名空间变量，并对 sys.stage 返回当前阶段名称。
func (s *stageRuntime) GetVar(namespace, key string) (string, error) {
	if namespace == value.SysNamespace && key == "stage" {
		return s.stageName, nil
	}
	return s.parent.GetVar(namespace, key)
}

// SetRunnerVar 在非 guard 且为 command 类型时写入 runner 作用域变量。
func (s *stageRuntime) SetRunnerVar(key, val string) error {
	if s.isGuard || s.PipelineKind() != commonpipeline.KindCommand {
		return fmt.Errorf("ctx.set_var is not allowed in guard or query stage")
	}
	return s.parent.SetRunnerVar(key, val)
}

// CallBinding 调用插件步骤；guard 阶段强制以只读同步能力校验调用。
func (s *stageRuntime) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	if s.isGuard {
		kind = commonpipeline.KindQuery
		mode = commonpipeline.ModeSync
	}
	if aware, ok := s.parent.(commonruntime.StageAware); ok {
		aware.UseStage(s.stageName)
	}
	return s.parent.CallBinding(stepType, args, kind, mode)
}

// Query 委托底层运行时执行只读子查询流水线。
func (s *stageRuntime) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	return s.parent.Query(pipelineName, inputs, secrets)
}

// Command 在非 guard 且为 command 类型时委托底层运行时调用子命令流水线。
func (s *stageRuntime) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if s.isGuard || s.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is not allowed in guard or query stage")
	}
	return s.parent.Command(pipelineName, inputs, secrets)
}

// FilterRunnerSecrets 按白名单筛选当前运行作用域内的密钥。
func (s *stageRuntime) FilterRunnerSecrets(keys []string) map[string]string {
	return s.parent.FilterRunnerSecrets(keys)
}

// Sleep 在非 guard 且为 async 模式时挂起等待指定时长。
func (s *stageRuntime) Sleep(d time.Duration) error {
	if s.isGuard || s.ExecutionMode() != commonpipeline.ModeAsync {
		return fmt.Errorf("ctx.sleep is not allowed in guard or sync stage")
	}
	return s.parent.Sleep(d)
}

// WaitEvent 在非 guard 且为 async 模式时等待匹配的外部事件或超时。
func (s *stageRuntime) WaitEvent(event, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
	if s.isGuard || s.ExecutionMode() != commonpipeline.ModeAsync {
		return nil, false, fmt.Errorf("ctx.wait_event is not allowed in guard or sync stage")
	}
	return s.parent.WaitEvent(event, matchKey, timeout)
}

// ListBindingTypes 返回当前阶段允许调用的步骤类型列表；guard 阶段按 query/sync 过滤。
func (s *stageRuntime) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if s.isGuard {
		kind = commonpipeline.KindQuery
		mode = commonpipeline.ModeSync
	}
	return s.parent.ListBindingTypes(kind, mode)
}
