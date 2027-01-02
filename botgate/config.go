package botgate

import (
	"fmt"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// CallLimits 配置派生调用（子流水线与步骤）的系统级上限。
type CallLimits = commonpipeline.CallLimits

const (
	// Unlimited 在用作 MaxDepth 或 MaxCalls 时表示不限制。
	Unlimited = commonpipeline.Unlimited
	// DefaultMaxDepth 是系统默认的子调用最大嵌套深度。
	DefaultMaxDepth = commonpipeline.DefaultMaxDepth
	// DefaultMaxCalls 是系统默认的派生调用最大总次数。
	DefaultMaxCalls = commonpipeline.DefaultMaxCalls
)

// Config 是 BotGate 内核的纯 Go 嵌入配置。
// 调用方需自行完成配置文件与环境变量解析，再将结果传入 New。
type Config struct {
	// DBPath 是内核 runs 数据库（botgate.db）的文件路径或 ":memory:"。
	DBPath string `koanf:"db_path" json:"db_path" yaml:"db_path"`
	// WorkflowsDBPath 是持久化工作流数据库（workflows.db）的文件路径或 ":memory:"。
	WorkflowsDBPath string `koanf:"workflows_db_path" json:"workflows_db_path" yaml:"workflows_db_path"`
	// PipelinesDir 是存放 *.star 流水线脚本的目录路径。
	PipelinesDir string `koanf:"pipelines_dir" json:"pipelines_dir" yaml:"pipelines_dir"`
	// CallLimits 是派生调用的默认系统上限。
	CallLimits CallLimits `koanf:"call_limits" json:"call_limits" yaml:"call_limits"`
	// WorkerName 是持久化工作流执行器的名称。
	WorkerName string `koanf:"worker_name" json:"worker_name" yaml:"worker_name"`
}

// Validate 校验内核配置的不变量。
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.WorkflowsDBPath == "" {
		return fmt.Errorf("workflows_db_path is required")
	}
	if c.PipelinesDir == "" {
		return fmt.Errorf("pipelines_dir is required")
	}
	if c.CallLimits.MaxDepth < Unlimited {
		return fmt.Errorf("call_limits.max_depth must be >= -1, got %d", c.CallLimits.MaxDepth)
	}
	if c.CallLimits.MaxCalls < Unlimited {
		return fmt.Errorf("call_limits.max_calls must be >= -1, got %d", c.CallLimits.MaxCalls)
	}
	return nil
}
