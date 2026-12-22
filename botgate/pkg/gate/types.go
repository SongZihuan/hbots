package gate

import (
	"errors"
	"time"

	"github.com/SongZihuan/hbots/contract"
)

// Standard sentinel errors shared across Core and all Plugins/Bindings.
var (
	ErrUnauthorized      = errors.New("unauthorized")
	ErrForbidden         = errors.New("forbidden")
	ErrNotFound          = errors.New("not found")
	ErrInvalidState      = errors.New("invalid state")
	ErrInvalidKind       = errors.New("invalid pipeline kind")
	ErrNotImplemented    = errors.New("not implemented")
	ErrCallLimitExceeded = errors.New("call limit exceeded")
	ErrGuardDenied       = errors.New("guard denied")
)

// PipelineKind distinguishes state-mutating Commands from read-only Queries.
type PipelineKind = contract.PipelineKind

const (
	KindCommand = contract.KindCommand
	KindQuery   = contract.KindQuery
)

// ExecutionMode controls whether a pipeline runs synchronously (returns on completion)
// or asynchronously (returns on acceptance via the durable runtime).
type ExecutionMode = contract.ExecutionMode

const (
	ModeSync  = contract.ModeSync  // execute inline and return Output immediately
	ModeAsync = contract.ModeAsync // hand off to durable Runtime and return pending RunID
)

// StageKind distinguishes read-only Guard stages from execution Run stages.
type StageKind string

const (
	StageGuard StageKind = "guard"
	StageRun   StageKind = "run"
)

// PipelineStage represents one ordered top-level function in a Starlark pipeline.
type PipelineStage struct {
	Name string    `json:"name"`
	Kind StageKind `json:"kind"`
}

// Pipeline is a deterministic workflow definition loaded from a PipelineStore (e.g. Starlark *.star).
// Core is strictly passive and has zero concept of users, auth, or triggers.
type Pipeline struct {
	Name        string            `json:"name"`
	Kind        PipelineKind      `json:"kind"`
	Mode        ExecutionMode     `json:"mode"`
	Description string            `json:"description,omitempty"`
	Inputs      map[string]string `json:"inputs,omitempty"`
	MaxDepth    *int              `json:"max_depth,omitempty"`
	MaxCalls    *int              `json:"max_calls,omitempty"`
	FileName    string            `json:"file_name,omitempty"`
	Script      string            `json:"-"`
	Stages      []PipelineStage   `json:"stages,omitempty"`
	Steps       []StepSpec        `json:"steps,omitempty"`
}

// Validate checks that Pipeline declares a valid (Kind, Mode) combination:
//   - Kind must be "query" or "command".
//   - Mode must be "sync" or "async".
//   - "query" pipelines must always use "sync" mode.
func (p *Pipeline) Validate() error {
	if p == nil {
		return errors.New("pipeline is nil")
	}
	if p.Name == "" {
		return errors.New("pipeline name is required")
	}
	switch p.Kind {
	case KindQuery:
		if p.Mode != ModeSync {
			return errors.New("query pipeline must use mode=\"sync\"")
		}
	case KindCommand:
		if p.Mode != ModeSync && p.Mode != ModeAsync {
			return errors.New("command pipeline must declare mode=\"sync\" or mode=\"async\"")
		}
	default:
		return errors.New("pipeline must declare kind=\"query\" or kind=\"command\"")
	}
	if p.MaxDepth != nil && *p.MaxDepth < Unlimited {
		return errors.New("pipeline max_depth must be >= -1")
	}
	if p.MaxCalls != nil && *p.MaxCalls < Unlimited {
		return errors.New("pipeline max_calls must be >= -1")
	}
	return nil
}

// EffectiveKind returns the declared PipelineKind.
func (p *Pipeline) EffectiveKind() PipelineKind {
	return p.Kind
}

// ShouldRunAsync reports whether this pipeline runs via the durable async runtime.
func (p *Pipeline) ShouldRunAsync() bool {
	return p.Kind == KindCommand && p.Mode == ModeAsync
}

// StepSpec defines an atomic action invoked on a Plugin's StepExecutor (e.g. http.get, kv.get, auth.verify).
type StepSpec struct {
	ID     string         `json:"id"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config,omitempty"`
}

// RunStatus represents the lifecycle state of a pipeline run.
type RunStatus string

const (
	RunPending   RunStatus = "pending"
	RunRunning   RunStatus = "running"
	RunWaiting   RunStatus = "waiting"
	RunCompleted RunStatus = "completed"
	RunCancelled RunStatus = "cancelled"
	RunFailed    RunStatus = "failed"
)

// Run is a durable execution instance of a Pipeline.
// ActorID is an opaque optional audit label populated from vars.runner["actor_id"]
// (e.g. written by an auth plugin in guard_*); Core assigns no meaning to it.
type Run struct {
	ID           string         `json:"id"`
	PipelineName string         `json:"pipeline_name"`
	ActorID      string         `json:"actor_id,omitempty"`
	Inputs       map[string]any `json:"inputs,omitempty"`
	Status       RunStatus      `json:"status"`
	Error        string         `json:"error,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// ExecuteRequest is the single unified input for both Command and Query execution.
//   - Inputs:  plain request parameters passed to the pipeline.
//   - Secrets: inbound signed credentials / tokens (e.g. Authorization token, Webhook signature)
//     injected into the pipeline's `secrets.runner` namespace for guard_* verification and audit.
type ExecuteRequest struct {
	PipelineName string            `json:"pipeline"`
	Inputs       map[string]any    `json:"inputs,omitempty"`
	Secrets      map[string]string `json:"-"`
}

// ExecuteResult is the unified response for Command and Query execution.
type ExecuteResult struct {
	RunID  string         `json:"run_id,omitempty"`
	Status RunStatus      `json:"status"`
	Output map[string]any `json:"output,omitempty"`
}
