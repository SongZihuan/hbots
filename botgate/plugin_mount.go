package botgate

import (
	"context"
	"fmt"
	"log"
	"sync"

	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

// registrar 实现 contract.Registrar，用于在 Serve 阶段挂载插件能力。
type registrar struct {
	host         contract.Host
	mounted      map[string]struct{}
	onStep       func(contract.StepExecutor)
	onVar        func(namespace string, p contract.ValueProvider)
	onSecret     func(namespace string, p contract.ValueProvider)
	onBackground func(name string, fn func(ctx context.Context, host contract.Host) error)
	onMounted    func(contract.Plugin)
}

// Host 返回插件可用的宿主接口；在挂载阶段宿主支持断言为 contract.BackgroundHost 以注册受托管后台任务。
func (r *registrar) Host() contract.Host { return r.host }

// RegisterStep 注册插件提供的步骤执行器。
func (r *registrar) RegisterStep(exec contract.StepExecutor) {
	if r.onStep != nil {
		r.onStep(exec)
	}
}

// RegisterVarProvider 注册指定命名空间的变量提供器。
func (r *registrar) RegisterVarProvider(namespace string, p contract.ValueProvider) {
	if r.onVar != nil {
		r.onVar(namespace, p)
	}
}

// RegisterSecretProvider 注册指定命名空间的密钥提供器。
func (r *registrar) RegisterSecretProvider(namespace string, p contract.ValueProvider) {
	if r.onSecret != nil {
		r.onSecret(namespace, p)
	}
}

// AddBackground 注册由内核托管生命周期的插件后台任务。
func (r *registrar) AddBackground(name string, fn func(ctx context.Context, host contract.Host) error) {
	if fn == nil || r.onBackground == nil {
		return
	}
	r.onBackground(name, fn)
}

// mount 依次校验重名并调用各插件的 Register 方法完成挂载。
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
		if r.onMounted != nil {
			r.onMounted(p)
		}
		log.Printf("[botgate] mounted plugin %q", name)
	}
	return nil
}

// eventSignaler 定义内置 sys.emit_event 步骤向等待中工作流投递信号的接口。
type eventSignaler interface {
	SignalRun(ctx context.Context, runID string, signalName string, payload any) error
	MatchEvent(event commonflow.Event) int
}

// newBuiltinSteps 构造内核内置步骤执行器列表，并单独返回需在 Serve 中绑定与清理的流水线列表和事件发送执行器。
func newBuiltinSteps() ([]contract.StepExecutor, *sysListPipelinesExecutor, *sysEmitEventExecutor) {
	list := &sysListPipelinesExecutor{}
	emit := &sysEmitEventExecutor{}
	return []contract.StepExecutor{
		&logExecutor{},
		list,
		emit,
	}, list, emit
}

// logExecutor 将消息输出到网关日志并返回该消息。
type logExecutor struct{}

// Type 返回步骤类型名 "log"。
func (e *logExecutor) Type() string { return "log" }

// Capabilities 声明 log 步骤为只读且支持同步与异步模式。
func (e *logExecutor) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

// Execute 输出日志消息并原样返回该消息字段。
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
	mu        sync.RWMutex
	pipelines commonpipeline.Repository
}

// setPipelines 在 Serve 启动或退出时绑定或清空流水线仓储引用。
func (e *sysListPipelinesExecutor) setPipelines(p commonpipeline.Repository) {
	e.mu.Lock()
	e.pipelines = p
	e.mu.Unlock()
}

// getPipelines 并发安全地读取当前绑定的流水线仓储。
func (e *sysListPipelinesExecutor) getPipelines() commonpipeline.Repository {
	e.mu.RLock()
	p := e.pipelines
	e.mu.RUnlock()
	return p
}

// Type 返回步骤类型名 "sys.list_pipelines"。
func (e *sysListPipelinesExecutor) Type() string { return "sys.list_pipelines" }

// Capabilities 声明 sys.list_pipelines 步骤为只读且支持同步与异步模式。
func (e *sysListPipelinesExecutor) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

// Execute 从流水线仓储读取并返回全部已加载流水线列表。
func (e *sysListPipelinesExecutor) Execute(ctx context.Context, _ contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	repo := e.getPipelines()
	if repo == nil {
		return map[string]any{"pipelines": []*Pipeline{}}, nil
	}
	pipes, err := repo.List(ctx)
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
	mu       sync.RWMutex
	workflow eventSignaler
}

// setWorkflow 在 Serve 启动或退出时绑定或清空工作流信号发送器引用。
func (e *sysEmitEventExecutor) setWorkflow(w eventSignaler) {
	e.mu.Lock()
	e.workflow = w
	e.mu.Unlock()
}

// getWorkflow 并发安全地读取当前绑定的工作流信号发送器。
func (e *sysEmitEventExecutor) getWorkflow() eventSignaler {
	e.mu.RLock()
	w := e.workflow
	e.mu.RUnlock()
	return w
}

// Type 返回步骤类型名 "sys.emit_event"。
func (e *sysEmitEventExecutor) Type() string { return "sys.emit_event" }

// Capabilities 声明 sys.emit_event 步骤可能产生副作用且支持同步与异步模式。
func (e *sysEmitEventExecutor) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}
}

// Execute 向指定 run_id 或按事件名与匹配键匹配的等待中工作流发送事件信号。
func (e *sysEmitEventExecutor) Execute(ctx context.Context, step contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	eventName, _ := step.Config["event"].(string)
	matchKey, _ := step.Config["match_key"].(string)
	runID, _ := step.Config["run_id"].(string)
	payload, _ := step.Config["payload"].(map[string]any)
	if eventName == "" {
		return nil, fmt.Errorf("sys.emit_event requires 'event'")
	}
	wf := e.getWorkflow()
	matched := 0
	if runID != "" && wf != nil {
		if err := wf.SignalRun(ctx, runID, commonflow.SignalEvent, payload); err == nil {
			matched = 1
		}
	} else if wf != nil {
		matched = wf.MatchEvent(commonflow.Event{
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
