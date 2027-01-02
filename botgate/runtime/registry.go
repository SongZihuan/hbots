package runtime

import (
	"fmt"
	"sort"
	"sync"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/contract"
)

var _ commonruntime.StepRegistry = (*Registry)(nil)

// Registry 按步骤类型维护已注册的 StepExecutor（包含内置步骤与已挂载插件步骤）。
type Registry struct {
	mu        sync.RWMutex
	executors map[string]contract.StepExecutor
}

// NewRegistry 创建步骤注册表并注册初始执行器列表。
func NewRegistry(executors ...contract.StepExecutor) *Registry {
	r := &Registry{executors: make(map[string]contract.StepExecutor, len(executors))}
	for _, exec := range executors {
		r.Register(exec)
	}
	return r
}

// Register 注册或覆盖一个步骤执行器。
func (r *Registry) Register(exec contract.StepExecutor) {
	r.mu.Lock()
	r.executors[exec.Type()] = exec
	r.mu.Unlock()
}

// Get 按步骤类型查找已注册的执行器；未注册时返回错误。
func (r *Registry) Get(stepType string) (contract.StepExecutor, error) {
	r.mu.RLock()
	exec, ok := r.executors[stepType]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown step type %q (binding not mounted?)", stepType)
	}
	return exec, nil
}

// GetAllowed 仅在步骤能力允许运行于指定 (kind, mode) 流水线时返回对应执行器。
func (r *Registry) GetAllowed(stepType string, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (contract.StepExecutor, error) {
	exec, err := r.Get(stepType)
	if err != nil {
		return nil, err
	}
	if !contract.CapabilitiesOf(exec).Allows(kind, mode) {
		return nil, fmt.Errorf("step %q is not allowed in %s/%s pipeline", stepType, kind, mode)
	}
	return exec, nil
}

// Types 按字典序返回全部已注册的步骤类型。
func (r *Registry) Types() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.executors))
	for k := range r.executors {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// AllowedTypes 按字典序返回允许运行于指定 (kind, mode) 流水线的全部步骤类型。
func (r *Registry) AllowedTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.executors))
	for k, exec := range r.executors {
		if contract.CapabilitiesOf(exec).Allows(kind, mode) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
