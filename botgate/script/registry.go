package script

import (
	"fmt"
	"sort"
	"sync"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/contract"
)

// Registry holds StepExecutors keyed by step type (core steps + mounted Binding steps).
var _ commonscript.StepRegistry = (*Registry)(nil)

type Registry struct {
	mu        sync.RWMutex
	executors map[string]contract.StepExecutor
}

func NewRegistry(executors ...contract.StepExecutor) *Registry {
	r := &Registry{executors: make(map[string]contract.StepExecutor, len(executors))}
	for _, exec := range executors {
		r.Register(exec)
	}
	return r
}

func (r *Registry) Register(exec contract.StepExecutor) {
	r.mu.Lock()
	r.executors[exec.Type()] = exec
	r.mu.Unlock()
}

func (r *Registry) Get(stepType string) (contract.StepExecutor, error) {
	r.mu.RLock()
	exec, ok := r.executors[stepType]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown step type %q (binding not mounted?)", stepType)
	}
	return exec, nil
}

// GetAllowed returns the StepExecutor for stepType only if its capabilities permit
// running inside a pipeline of the given (kind, mode).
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

// Types returns all registered step types in deterministic sorted order.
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

// AllowedTypes returns all registered step types permitted for a pipeline of (kind, mode)
// in deterministic sorted order.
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
