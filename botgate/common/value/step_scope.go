package value

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/contract"
)

// secretHandle 标识一个命名空间与键组成的密钥句柄。
type secretHandle struct{ ns, key string }

// ScopedStepResolver 对单个步骤执行最小权限的命名空间与密钥句柄访问控制。
type ScopedStepResolver struct {
	inner   contract.ValueResolver
	sys     map[string]string
	bound   map[string]struct{}
	handles map[secretHandle]struct{}
	secrets bool
}

// ScopeStepState 将 StepState 的 Vars 与 Secrets 裁剪为仅允许访问 sys、runner、
// 步骤声明的 BoundNamespaces 以及步骤配置中显式传入的密钥句柄。
func ScopeStepState(state *contract.StepState, exec contract.StepExecutor, step contract.StepSpec, sys map[string]string) *contract.StepState {
	if state == nil {
		state = &contract.StepState{}
	}
	out := *state
	bound := boundNamespaces(exec)
	out.Vars = &ScopedStepResolver{inner: state.Vars, sys: copySys(sys), bound: bound}
	out.Secrets = &ScopedStepResolver{inner: state.Secrets, bound: bound, handles: collectSecretHandlesMap(step.Config), secrets: true}
	return &out
}

// Get 在权限范围内读取命名空间键值；超出步骤绑定范围时返回拒绝错误。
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

// boundNamespaces 提取步骤通过 StepNamespaceBinder 声明的可访问命名空间集合（排除保留命名空间）。
func boundNamespaces(exec contract.StepExecutor) map[string]struct{} {
	out := map[string]struct{}{}
	if binder, ok := exec.(contract.StepNamespaceBinder); ok {
		for _, ns := range binder.BoundNamespaces() {
			if ns != "" && ns != RunNamespace && ns != SysNamespace {
				out[ns] = struct{}{}
			}
		}
	}
	return out
}

// collectSecretHandlesMap 遍历步骤配置并收集所有显式引用的密钥句柄集合。
func collectSecretHandlesMap(v any) map[secretHandle]struct{} {
	out := map[secretHandle]struct{}{}
	collectSecretHandles(v, out)
	return out
}

// collectSecretHandles 递归遍历值树并将发现的密钥句柄写入 out。
func collectSecretHandles(v any, out map[secretHandle]struct{}) {
	switch val := v.(type) {
	case contract.SecretRef:
		out[secretHandle{ns: val.Namespace, key: val.Key}] = struct{}{}
	case contract.SecretTemplate:
		for _, ref := range val.Refs {
			out[secretHandle{ns: ref.Namespace, key: ref.Key}] = struct{}{}
		}
	case map[string]any:
		if len(val) == 1 {
			if raw, ok := val[contract.SecretMarkerKey]; ok {
				if ref, ok := markerRef(raw); ok {
					out[secretHandle{ns: ref.Namespace, key: ref.Key}] = struct{}{}
				}
				return
			}
			if raw, ok := val[contract.SecretTplMarkerKey]; ok {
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

// markerRef 从密钥标记映射中解析出 SecretRef 及其是否有效。
func markerRef(raw any) (contract.SecretRef, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return contract.SecretRef{}, false
	}
	ns, _ := m["ns"].(string)
	key, _ := m["key"].(string)
	return contract.SecretRef{Namespace: ns, Key: key}, key != ""
}
