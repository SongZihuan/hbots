package core

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// PipelineRepository loads Starlark pipelines and Core's built-in sys.* pipelines.
type PipelineRepository interface {
	Get(ctx context.Context, name string) (*gate.Pipeline, error)
	List(ctx context.Context) ([]*gate.Pipeline, error)
}

// PreFlightResult carries runner vars and secrets produced during leading guard_*
// execution so they persist into the async workflow runtime.
type PreFlightResult struct {
	NextStage  int
	RunVars    map[string]string
	RunSecrets map[string]string
}

// ScriptRunner executes synchronous Starlark pipelines (kind="query" or mode="sync") inline,
// as well as leading pre-flight guard stages before launching async workflows.
type ScriptRunner interface {
	RunSync(ctx context.Context, p *gate.Pipeline, state *plugin.StepState, initialSecrets map[string]string) (map[string]any, error)
	RunPreFlightGuards(ctx context.Context, p *gate.Pipeline, state *plugin.StepState, initialSecrets map[string]string) (*PreFlightResult, error)
}

// StartRunRequest carries inputs, runner vars/secrets, and call budget required to
// launch a durable pipeline run.
type StartRunRequest struct {
	RunID      string
	Pipeline   *gate.Pipeline
	Inputs     map[string]any
	RunVars    map[string]string
	RunSecrets map[string]string
	Budget     *CallBudgetSnapshot
	StartStage int
}

// WorkflowRunner abstracts the durable async workflow engine (v0.1 go-workflows -> future Temporal).
type WorkflowRunner interface {
	StartRun(ctx context.Context, req StartRunRequest) error
	SignalRun(ctx context.Context, runID string, signalName string, payload any) error
	CancelRun(ctx context.Context, runID string, reason string) error
}

// Event represents an inbound external webhook or system signal routed to waiting runs.
type Event struct {
	Name     string         `json:"name"`
	MatchKey string         `json:"match_key"`
	Payload  map[string]any `json:"payload,omitempty"`
}

// EventRouter is optionally implemented by WorkflowRunner to route inbound events to waiting runs.
type EventRouter interface {
	MatchEvent(event Event) int
}

// Store persists ONLY the 1 pure Core entity in botgate.db: Runs.
// Identities belong to plugins/auth, Messages to plugins/channel, Works to plugins/work,
// KV entries to plugins/kv, schedules to plugins/cron, and event_watches to internal/workflow.
type Store interface {
	CreateRun(ctx context.Context, run *gate.Run) error
	GetRun(ctx context.Context, id string) (*gate.Run, error)
	UpdateRunStatus(ctx context.Context, id string, status gate.RunStatus, errMsg string) error
}
