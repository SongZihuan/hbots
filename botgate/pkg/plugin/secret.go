package plugin

import (
	"context"
	"fmt"
	"strings"
)

// Canonical JSON-safe marker keys for opaque secret references.
// Because secrets are represented as markers in script/activity payloads,
// plaintext secrets are NEVER persisted to workflows.db or botgate.db and
// NEVER visible to Starlark scripts or Agents.
const (
	SecretMarkerKey    = "$botgate_secret"
	SecretTplMarkerKey = "$botgate_secret_tpl"
)

// SecretRef is an opaque handle referencing a secret in a ValueResolver namespace.
type SecretRef struct {
	Namespace string `json:"ns,omitempty"`
	Key       string `json:"key"`
}

// Redacted returns a safe, non-sensitive display string for logs and scripts.
func (s SecretRef) Redacted() string {
	if s.Namespace != "" {
		return fmt.Sprintf("<secret:%s.%s>", s.Namespace, s.Key)
	}
	return fmt.Sprintf("<secret:%s>", s.Key)
}

// ToMarker encodes SecretRef as a JSON-safe opaque map for activity payloads.
func (s SecretRef) ToMarker() map[string]any {
	return map[string]any{
		SecretMarkerKey: map[string]any{
			"ns":  s.Namespace,
			"key": s.Key,
		},
	}
}

// SecretTemplate formats a string containing `{}` placeholders filled with SecretRefs.
// Plaintext substitution happens ONLY inside a Plugin (e.g. http) at execution time.
type SecretTemplate struct {
	Template string      `json:"template"`
	Refs     []SecretRef `json:"refs"`
}

// Redacted returns the template with every secret placeholder redacted.
func (t SecretTemplate) Redacted() string {
	out := t.Template
	for _, ref := range t.Refs {
		out = strings.Replace(out, "{}", ref.Redacted(), 1)
	}
	return out
}

// ToMarker encodes SecretTemplate as a JSON-safe opaque map for activity payloads.
func (t SecretTemplate) ToMarker() map[string]any {
	refs := make([]any, len(t.Refs))
	for i, r := range t.Refs {
		refs[i] = map[string]any{
			"ns":  r.Namespace,
			"key": r.Key,
		}
	}
	return map[string]any{
		SecretTplMarkerKey: map[string]any{
			"template": t.Template,
			"refs":     refs,
		},
	}
}

// ResolveSecrets recursively walks an arbitrary value (maps/slices) and replaces any
// opaque SecretRef or SecretTemplate markers with real secret strings resolved via resolver.
// Only Plugins performing out-of-band I/O (such as plugins/http) should call this.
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
