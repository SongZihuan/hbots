package pipeline

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/SongZihuan/hbots/botgate/internal/core"
	"github.com/SongZihuan/hbots/contract"
)

// RunNamespace is the reserved namespace name for runner-owned per-run vars and secrets
// (`vars.runner` and `secrets.runner`).
const RunNamespace = core.RunNamespace

// SysNamespace is the reserved read-only namespace for run metadata.
const SysNamespace = core.SysNamespace

// IsReservedRunnerVarKey reports whether key targets a kernel-reserved identity
// variable that Starlark scripts must never overwrite via ctx.set_var.
func IsReservedRunnerVarKey(key string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(key), RunNamespace+".")
	switch trimmed {
	case "actor_id", "actor_name", "actor_roles":
		return true
	default:
		return false
	}
}

// RunScopedResolver resolves keys from a per-run map when namespace == "runner"
// and falls back to the global ValueResolver for all other namespaces.
type RunScopedResolver struct {
	mu       sync.RWMutex
	local    map[string]string
	fallback contract.ValueResolver
}

// NewRunScopedResolver wraps fallback with an optional initial copy of per-run entries.
func NewRunScopedResolver(fallback contract.ValueResolver, initial map[string]string) *RunScopedResolver {
	cp := make(map[string]string, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &RunScopedResolver{
		local:    cp,
		fallback: fallback,
	}
}

func (r *RunScopedResolver) Set(key, value string) {
	r.mu.Lock()
	r.local[key] = value
	r.mu.Unlock()
}

func (r *RunScopedResolver) Snapshot() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.local) == 0 {
		return nil
	}
	out := make(map[string]string, len(r.local))
	for k, v := range r.local {
		out[k] = v
	}
	return out
}

func (r *RunScopedResolver) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == RunNamespace {
		r.mu.RLock()
		val, ok := r.local[key]
		r.mu.RUnlock()
		if !ok {
			return "", fmt.Errorf("runner %q not set", key)
		}
		return val, nil
	}
	if r.fallback == nil {
		return "", fmt.Errorf("value provider not configured for namespace %q", namespace)
	}
	return r.fallback.Get(ctx, namespace, key)
}

// StageAware lets a HostBridge record the current Starlark stage for Step sys.
type StageAware interface {
	UseStage(name string)
}
