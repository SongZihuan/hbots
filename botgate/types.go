package botgate

import "github.com/SongZihuan/hbots/botgate/internal/core"

// CallLimits configures system-wide ceiling limits for derived calls (pipelines & steps).
type CallLimits = core.CallLimits

const (
	Unlimited       = core.Unlimited
	DefaultMaxDepth = core.DefaultMaxDepth
	DefaultMaxCalls = core.DefaultMaxCalls
)

// RunStatus represents the lifecycle state of a pipeline run.
type RunStatus = core.RunStatus

const (
	RunPending   = core.RunPending
	RunRunning   = core.RunRunning
	RunWaiting   = core.RunWaiting
	RunCompleted = core.RunCompleted
	RunCancelled = core.RunCancelled
	RunFailed    = core.RunFailed
)

// ExecuteRequest and ExecuteResult are the unified input and output types for Command and Query.
type (
	ExecuteRequest = core.ExecuteRequest
	ExecuteResult  = core.ExecuteResult
	Pipeline       = core.Pipeline
)

// Standard sentinel errors returned by Command and Query.
var (
	ErrUnauthorized      = core.ErrUnauthorized
	ErrForbidden         = core.ErrForbidden
	ErrNotFound          = core.ErrNotFound
	ErrInvalidState      = core.ErrInvalidState
	ErrInvalidKind       = core.ErrInvalidKind
	ErrNotImplemented    = core.ErrNotImplemented
	ErrCallLimitExceeded = core.ErrCallLimitExceeded
	ErrGuardDenied       = core.ErrGuardDenied
)
