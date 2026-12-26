package core

import "context"

// Gate is the standard Inbound contract exposed by BotGate Core.
// All transports and external systems interact with Core strictly through these 2 primitives.
// Method signatures use context.Context plus public gate types so downstream callers
// can depend on this contract without importing botgate internals.
type Gate interface {
	Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error)
	Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error)
}

// SubPipelineSecretsFunc transforms forwarded secrets for a nested sub-pipeline call.
type SubPipelineSecretsFunc func(parentPipeline string, parentInputs map[string]any, childPipeline string, childInputs map[string]any, secrets map[string]string) (map[string]string, error)

// PipelineStore is a storage-agnostic domain port for reading user-defined pipelines
// regardless of whether they live on disk, in SQLite/Postgres, Git, or object storage.
type PipelineStore interface {
	Get(ctx context.Context, name string) (*Pipeline, error)
	List(ctx context.Context) ([]*Pipeline, error)
}

const (
	// Unlimited disables a call limit when used as MaxDepth or MaxCalls.
	Unlimited = -1
	// DefaultMaxDepth is the system default maximum call nesting depth.
	DefaultMaxDepth = 8
	// DefaultMaxCalls is the system default maximum total derived calls (-1 = unlimited).
	DefaultMaxCalls = Unlimited
)

// CallLimits configures system-wide ceiling limits for derived calls (pipelines & steps).
// A value of 0 falls back to the package default; -1 (Unlimited) disables the limit.
type CallLimits struct {
	MaxDepth int `koanf:"max_depth" json:"max_depth" yaml:"max_depth"`
	MaxCalls int `koanf:"max_calls" json:"max_calls" yaml:"max_calls"`
}

// Normalize returns effective system limits with zero values resolved to defaults.
func (l CallLimits) Normalize() CallLimits {
	out := l
	if out.MaxDepth == 0 {
		out.MaxDepth = DefaultMaxDepth
	} else if out.MaxDepth < Unlimited {
		out.MaxDepth = Unlimited
	}
	if out.MaxCalls == 0 {
		out.MaxCalls = DefaultMaxCalls
	} else if out.MaxCalls < Unlimited {
		out.MaxCalls = Unlimited
	}
	return out
}
