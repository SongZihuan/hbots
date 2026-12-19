package pipeline

import (
	"context"
	"fmt"
	"log"

	"github.com/SongZihuan/hbots/botgate/internal/internal/core"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// LogExecutor prints a message to the gateway log and returns it as output.
type LogExecutor struct{}

func (e *LogExecutor) Type() string { return "log" }

func (e *LogExecutor) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: true, Modes: plugin.StepBoth}
}

func (e *LogExecutor) Execute(_ context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	msg, _ := step.Config["message"].(string)
	pipeName, runID := "query", "-"
	if state.Run != nil {
		pipeName = state.Run.PipelineName
		runID = state.Run.ID
	}
	log.Printf("[pipeline:%s run:%s step:%s] %s", pipeName, runID, step.ID, msg)
	return map[string]any{"message": msg}, nil
}

// SysListPipelinesExecutor lists all pipelines loaded from the PipelineRepository (`env.sys.list_pipelines`).
type SysListPipelinesExecutor struct {
	Pipelines core.PipelineRepository
}

func (e *SysListPipelinesExecutor) Type() string { return "sys.list_pipelines" }

func (e *SysListPipelinesExecutor) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: true, Modes: plugin.StepBoth}
}

func (e *SysListPipelinesExecutor) Execute(ctx context.Context, _ gate.StepSpec, _ *plugin.StepState) (map[string]any, error) {
	if e.Pipelines == nil {
		return map[string]any{"pipelines": []*gate.Pipeline{}}, nil
	}
	pipes, err := e.Pipelines.List(ctx)
	if err != nil {
		return nil, err
	}
	if pipes == nil {
		pipes = []*gate.Pipeline{}
	}
	return map[string]any{"pipelines": pipes}, nil
}

// SysEmitEventExecutor routes an event signal to waiting workflows (`env.sys.emit_event`).
type SysEmitEventExecutor struct {
	Workflow core.WorkflowRunner
}

func (e *SysEmitEventExecutor) Type() string { return "sys.emit_event" }

func (e *SysEmitEventExecutor) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: false, Modes: plugin.StepBoth}
}

func (e *SysEmitEventExecutor) Execute(ctx context.Context, step gate.StepSpec, _ *plugin.StepState) (map[string]any, error) {
	eventName, _ := step.Config["event"].(string)
	matchKey, _ := step.Config["match_key"].(string)
	runID, _ := step.Config["run_id"].(string)
	payload, _ := step.Config["payload"].(map[string]any)
	if eventName == "" {
		return nil, fmt.Errorf("sys.emit_event requires 'event'")
	}
	matched := 0
	if runID != "" && e.Workflow != nil {
		if err := e.Workflow.SignalRun(ctx, runID, core.SignalEvent, payload); err == nil {
			matched = 1
		}
	} else if router, ok := e.Workflow.(core.EventRouter); ok {
		matched = router.MatchEvent(core.Event{
			Name:     eventName,
			MatchKey: matchKey,
			Payload:  payload,
		})
	}
	return map[string]any{
		"event":   eventName,
		"matched": matched,
	}, nil
}
