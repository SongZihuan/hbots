package core

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

const (
	RunNamespace = "runner"
	SysNamespace = "sys"
)

// SysValues is the canonical read-only sys namespace shared by Starlark and Steps.
func SysValues(runID, pipeline, stage, actorID string) map[string]string {
	return map[string]string{"run_id": runID, "pipeline": pipeline, "stage": stage, "actor_id": actorID}
}

// LookupSys returns a read-only sys key or an error when the key is unknown.
func LookupSys(sys map[string]string, key string) (string, error) {
	if val, ok := sys[key]; ok {
		return val, nil
	}
	return "", fmt.Errorf("sys %q not set", key)
}

type sysOverlay struct {
	inner plugin.ValueResolver
	sys   map[string]string
}

func (s sysOverlay) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == SysNamespace {
		return LookupSys(s.sys, key)
	}
	if s.inner == nil {
		return "", fmt.Errorf("value provider not configured for namespace %q", namespace)
	}
	return s.inner.Get(ctx, namespace, key)
}

// AttachSys hangs a read-only sys namespace on vars without exposing a setter.
func AttachSys(inner plugin.ValueResolver, sys map[string]string) plugin.ValueResolver {
	return sysOverlay{inner: inner, sys: copySys(sys)}
}

type secretHandle struct{ ns, key string }

// ScopedStepResolver enforces least-privilege namespace access for one Step.
type ScopedStepResolver struct {
	inner   plugin.ValueResolver
	sys     map[string]string
	bound   map[string]struct{}
	handles map[secretHandle]struct{}
	secrets bool
}

// ScopeStepState clips Vars/Secrets to sys, runner, BoundNamespaces, and config secret handles.
func ScopeStepState(state *plugin.StepState, exec plugin.StepExecutor, step gate.StepSpec, sys map[string]string) *plugin.StepState {
	if state == nil {
		state = &plugin.StepState{}
	}
	out := *state
	bound := boundNamespaces(exec)
	out.Vars = &ScopedStepResolver{inner: state.Vars, sys: copySys(sys), bound: bound}
	out.Secrets = &ScopedStepResolver{inner: state.Secrets, bound: bound, handles: CollectSecretHandles(step.Config), secrets: true}
	return &out
}

func (r *ScopedStepResolver) Get(ctx context.Context, namespace, key string) (string, error) {
	if !r.secrets && namespace == SysNamespace {
		return LookupSys(r.sys, key)
	}
	_, bound := r.bound[namespace]
	_, handle := r.handles[secretHandle{ns: namespace, key: key}]
	if namespace == RunNamespace || bound || (r.secrets && handle) {
		if r.inner == nil {
			return "", fmt.Errorf("namespace %q is not available", namespace)
		}
		return r.inner.Get(ctx, namespace, key)
	}
	if r.secrets {
		return "", fmt.Errorf("secret %s.%s is not bound to this step", namespace, key)
	}
	return "", fmt.Errorf("namespace %q is not bound to this step", namespace)
}

func boundNamespaces(exec plugin.StepExecutor) map[string]struct{} {
	out := map[string]struct{}{}
	if binder, ok := exec.(plugin.StepNamespaceBinder); ok {
		for _, ns := range binder.BoundNamespaces() {
			if ns != "" && ns != RunNamespace && ns != SysNamespace {
				out[ns] = struct{}{}
			}
		}
	}
	return out
}

func copySys(sys map[string]string) map[string]string {
	out := make(map[string]string, len(sys))
	for k, v := range sys {
		out[k] = v
	}
	return out
}

// CollectSecretHandles walks a value and returns explicit secret (namespace, key) pairs.
func CollectSecretHandles(v any) map[secretHandle]struct{} {
	out := map[secretHandle]struct{}{}
	collectSecretHandles(v, out)
	return out
}

func collectSecretHandles(v any, out map[secretHandle]struct{}) {
	switch val := v.(type) {
	case plugin.SecretRef:
		out[secretHandle{ns: val.Namespace, key: val.Key}] = struct{}{}
	case plugin.SecretTemplate:
		for _, ref := range val.Refs {
			out[secretHandle{ns: ref.Namespace, key: ref.Key}] = struct{}{}
		}
	case map[string]any:
		if len(val) == 1 {
			if raw, ok := val[plugin.SecretMarkerKey]; ok {
				if ref, ok := markerRef(raw); ok {
					out[secretHandle{ns: ref.Namespace, key: ref.Key}] = struct{}{}
				}
				return
			}
			if raw, ok := val[plugin.SecretTplMarkerKey]; ok {
				if m, ok := raw.(map[string]any); ok {
					refs, _ := m["refs"].([]any)
					for _, rr := range refs {
						if ref, ok := markerRef(rr); ok {
							out[secretHandle{ns: ref.Namespace, key: ref.Key}] = struct{}{}
						}
					}
				}
				return
			}
		}
		for _, item := range val {
			collectSecretHandles(item, out)
		}
	case []any:
		for _, item := range val {
			collectSecretHandles(item, out)
		}
	}
}

func markerRef(raw any) (plugin.SecretRef, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return plugin.SecretRef{}, false
	}
	ns, _ := m["ns"].(string)
	key, _ := m["key"].(string)
	return plugin.SecretRef{Namespace: ns, Key: key}, key != ""
}

// ActorIDFromState returns the run actor id from Run metadata or vars.runner.
func ActorIDFromState(ctx context.Context, state *plugin.StepState) string {
	if state == nil {
		return ""
	}
	if state.Run != nil && state.Run.ActorID != "" {
		return state.Run.ActorID
	}
	if state.Vars != nil {
		if actor, err := state.Vars.Get(ctx, RunNamespace, "actor_id"); err == nil {
			return actor
		}
	}
	return ""
}

// SysFromState builds sys metadata from a StepState and pipeline/stage names.
func SysFromState(ctx context.Context, state *plugin.StepState, pipelineName, stage string) map[string]string {
	runID := ""
	if state != nil && state.Run != nil {
		runID = state.Run.ID
		if pipelineName == "" {
			pipelineName = state.Run.PipelineName
		}
	}
	return SysValues(runID, pipelineName, stage, ActorIDFromState(ctx, state))
}
