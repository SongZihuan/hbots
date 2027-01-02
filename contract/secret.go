package contract

import (
	"context"
	"fmt"
	"strings"
)

// 不透明密钥引用的规范 JSON 安全标记键。
const (
	SecretMarkerKey    = "$botgate_secret"
	SecretTplMarkerKey = "$botgate_secret_tpl"
)

// SecretRef 表示指向某个 [ValueResolver] 命名空间中密钥的不透明句柄。
type SecretRef struct {
	Namespace string `json:"ns,omitempty"`
	Key       string `json:"key"`
}

// Redacted 返回适合写入日志与脚本的安全脱敏文本。
func (s SecretRef) Redacted() string {
	if s.Namespace != "" {
		return fmt.Sprintf("<secret:%s.%s>", s.Namespace, s.Key)
	}
	return fmt.Sprintf("<secret:%s>", s.Key)
}

// ToMarker 将 SecretRef 编码为 JSON 安全的不透明标记映射。
func (s SecretRef) ToMarker() map[string]any {
	return map[string]any{SecretMarkerKey: map[string]any{"ns": s.Namespace, "key": s.Key}}
}

// SecretTemplate 使用 [SecretRef] 切片按顺序填充模板中的 `{}` 占位符。
type SecretTemplate struct {
	Template string      `json:"template"`
	Refs     []SecretRef `json:"refs"`
}

// Redacted 返回已将全部密钥占位符脱敏后的模板文本。
func (t SecretTemplate) Redacted() string {
	out := t.Template
	for _, ref := range t.Refs {
		out = strings.Replace(out, "{}", ref.Redacted(), 1)
	}
	return out
}

// ToMarker 将 SecretTemplate 编码为 JSON 安全的不透明标记映射。
func (t SecretTemplate) ToMarker() map[string]any {
	refs := make([]any, len(t.Refs))
	for i, r := range t.Refs {
		refs[i] = map[string]any{"ns": r.Namespace, "key": r.Key}
	}
	return map[string]any{SecretTplMarkerKey: map[string]any{"template": t.Template, "refs": refs}}
}

// ResolveSecrets 递归遍历映射与切片，并通过 resolver 替换其中的全部密钥标记。
func ResolveSecrets(ctx context.Context, v any, resolver ValueResolver) (any, error) {
	switch val := v.(type) {
	case SecretRef:
		if resolver == nil {
			return "", fmt.Errorf("secret resolver not configured for %s", val.Redacted())
		}
		return resolver.Get(ctx, val.Namespace, val.Key)
	case SecretTemplate:
		if resolver == nil {
			return "", fmt.Errorf("secret resolver not configured for template")
		}
		out := val.Template
		for _, ref := range val.Refs {
			sec, err := resolver.Get(ctx, ref.Namespace, ref.Key)
			if err != nil {
				return "", err
			}
			out = strings.Replace(out, "{}", sec, 1)
		}
		return out, nil
	case map[string]any:
		if len(val) == 1 {
			if raw, ok := val[SecretMarkerKey]; ok {
				ref, err := parseSecretRefMap(raw)
				if err != nil {
					return nil, err
				}
				return ResolveSecrets(ctx, ref, resolver)
			}
			if raw, ok := val[SecretTplMarkerKey]; ok {
				tpl, err := parseSecretTplMap(raw)
				if err != nil {
					return nil, err
				}
				return ResolveSecrets(ctx, tpl, resolver)
			}
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			r, err := ResolveSecrets(ctx, item, resolver)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			r, err := ResolveSecrets(ctx, item, resolver)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	default:
		return v, nil
	}
}

// parseSecretRefMap 从标记载荷中解析 [SecretRef]。
func parseSecretRefMap(raw any) (SecretRef, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return SecretRef{}, fmt.Errorf("invalid secret marker")
	}
	ns, _ := m["ns"].(string)
	key, _ := m["key"].(string)
	if key == "" {
		return SecretRef{}, fmt.Errorf("secret marker missing key")
	}
	return SecretRef{Namespace: ns, Key: key}, nil
}

// parseSecretTplMap 从标记载荷中解析 [SecretTemplate]。
func parseSecretTplMap(raw any) (SecretTemplate, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return SecretTemplate{}, fmt.Errorf("invalid secret template marker")
	}
	tpl, _ := m["template"].(string)
	rawRefs, _ := m["refs"].([]any)
	refs := make([]SecretRef, 0, len(rawRefs))
	for _, rr := range rawRefs {
		ref, err := parseSecretRefMap(rr)
		if err != nil {
			return SecretTemplate{}, err
		}
		refs = append(refs, ref)
	}
	return SecretTemplate{Template: tpl, Refs: refs}, nil
}
