package botgate

import (
	"context"
	"fmt"
	"log"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/internal/workflow"
	"github.com/SongZihuan/hbots/contract"
)

type registrar struct {
	host         contract.Host
	mounted      map[string]struct{}
	onStep       func(contract.StepExecutor)
	onVar        func(namespace string, p contract.ValueProvider)
	onSecret     func(namespace string, p contract.ValueProvider)
	onBackground func(name string, fn func(ctx context.Context, host contract.Host) error)
}

func (r *registrar) Host() contract.Host { return r.host }

func (r *registrar) RegisterStep(exec contract.StepExecutor) {
	if r.onStep != nil {
		r.onStep(exec)
	}
}

func (r *registrar) RegisterVarProvider(namespace string, p contract.ValueProvider) {
	if r.onVar != nil {
		r.onVar(namespace, p)
	}
}

func (r *registrar) RegisterSecretProvider(namespace string, p contract.ValueProvider) {
	if r.onSecret != nil {
		r.onSecret(namespace, p)
	}
}

func (r *registrar) AddBackground(name string, fn func(ctx context.Context, host contract.Host) error) {
	if fn == nil || r.onBackground == nil {
		return
	}
	r.onBackground(name, fn)
}

func (r *registrar) mount(plugins ...contract.Plugin) error {
	for _, p := range plugins {
		if p == nil {
			continue
		}
		name := p.Name()
		if _, dup := r.mounted[name]; dup {
			return fmt.Errorf("duplicate plugin %q", name)
		}
		if err := p.Register(r); err != nil {
			return fmt.Errorf("register plugin %q: %w", name, err)
		}
		r.mounted[name] = struct{}{}
		log.Printf("[botgate] mounted plugin %q", name)
	}
	return nil
}

type eventSignaler interface {
	SignalRun(ctx context.Context, runID string, signalName string, payload any) error
	MatchEvent(event workflow.Event) int
}

func newBuiltinSteps(pipelines commonpipeline.Repository) ([]contract.StepExecutor, *sysEmitEventExecutor) {
	emit := &sysEmitEventExecutor{}
	return []contract.StepExecutor{
		&logExecutor{},
		&sysListPipelinesExecutor{pipelines: pipelines},
		emit,
	}, emit
}

// logExecutor 将消息输出到网关日志并返回该消息。
type logExecutor struct{}

func (e *logExecutor) Type() string { return "log" }

func (e *logExecutor) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

func (e *logExecutor) Execute(_ context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	msg, _ := step.Config["message"].(string)
	pipeName, runID := "query", "-"
	if state.Run != nil {
		pipeName = state.Run.PipelineName
		runID = state.Run.ID
	}
	log.Printf("[pipeline:%s run:%s step:%s] %s", pipeName, runID, step.ID, msg)
	return map[string]any{"message": msg}, nil
}

// sysListPipelinesExecutor 列出流水线仓储中当前已加载的全部流水线（env.sys.list_pipelines）。
type sysListPipelinesExecutor struct {
	pipelines commonpipeline.Repository
}

func (e *sysListPipelinesExecutor) Type() string { return "sys.list_pipelines" }

func (e *sysListPipelinesExecutor) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

func (e *sysListPipelinesExecutor) Execute(ctx context.Context, _ contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	if e.pipelines == nil {
		return map[string]any{"pipelines": []*Pipeline{}}, nil
	}
	pipes, err := e.pipelines.List(ctx)
	if err != nil {
		return nil, err
	}
	if pipes == nil {
		pipes = []*Pipeline{}
	}
	return map[string]any{"pipelines": pipes}, nil
}

// sysEmitEventExecutor 将事件信号路由到正在等待的工作流（env.sys.emit_event）。
type sysEmitEventExecutor struct {
	workflow eventSignaler
}

func (e *sysEmitEventExecutor) Type() string { return "sys.emit_event" }

func (e *sysEmitEventExecutor) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}
}

func (e *sysEmitEventExecutor) Execute(ctx context.Context, step contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	eventName, _ := step.Config["event"].(string)
	matchKey, _ := step.Config["match_key"].(string)
	runID, _ := step.Config["run_id"].(string)
	payload, _ := step.Config["payload"].(map[string]any)
	if eventName == "" {
		return nil, fmt.Errorf("sys.emit_event requires 'event'")
	}
	matched := 0
	if runID != "" && e.workflow != nil {
		if err := e.workflow.SignalRun(ctx, runID, workflow.SignalEvent, payload); err == nil {
			matched = 1
		}
	} else if e.workflow != nil {
		matched = e.workflow.MatchEvent(workflow.Event{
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
