package botgate

import (
	"fmt"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Config is the pure Go embedding configuration for the BotGate kernel.
// Callers such as hbots parse files and environment variables themselves, then
// pass a populated Config into New. This type does not load files, read the
// environment, or depend on a configuration library.
type Config struct {
	DBPath          string
	WorkflowsDBPath string
	PipelinesDir    string
	PipelineStore   gate.PipelineStore
	CallLimits      gate.CallLimits
	WorkerName      string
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
