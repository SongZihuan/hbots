package botgate

import (
	"fmt"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Config is the pure Go embedding configuration for the BotGate kernel.
// Callers parse files and environment themselves and pass the result into New.
type Config struct {
	DBPath          string             `koanf:"db_path" json:"db_path" yaml:"db_path"`
	WorkflowsDBPath string             `koanf:"workflows_db_path" json:"workflows_db_path" yaml:"workflows_db_path"`
	PipelinesDir    string             `koanf:"pipelines_dir" json:"pipelines_dir" yaml:"pipelines_dir"`
	PipelineStore   gate.PipelineStore `koanf:"-" json:"-" yaml:"-"`
	CallLimits      gate.CallLimits    `koanf:"call_limits" json:"call_limits" yaml:"call_limits"`
	WorkerName      string             `koanf:"worker_name" json:"worker_name" yaml:"worker_name"`
}

// Validate checks kernel configuration invariants.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.WorkflowsDBPath == "" {
		return fmt.Errorf("workflows_db_path is required")
	}
	if c.PipelineStore == nil && c.PipelinesDir == "" {
		return fmt.Errorf("pipelines_dir is required")
	}
	if c.CallLimits.MaxDepth < gate.Unlimited {
		return fmt.Errorf("call_limits.max_depth must be >= -1, got %d", c.CallLimits.MaxDepth)
	}
	if c.CallLimits.MaxCalls < gate.Unlimited {
		return fmt.Errorf("call_limits.max_calls must be >= -1, got %d", c.CallLimits.MaxCalls)
	}
	return nil
}
