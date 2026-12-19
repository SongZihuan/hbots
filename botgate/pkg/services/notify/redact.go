package notify

import (
	"fmt"
	"strings"
)

const (
	secretMarkerKey    = "$botgate_secret"
	secretTplMarkerKey = "$botgate_secret_tpl"
)

var sensitiveKeys = map[string]struct{}{
	"token":          {},
	"secret":         {},
	"password":       {},
	"api_key":        {},
	"apikey":         {},
	"authorization":  {},
	"access_token":   {},
	"refresh_token":  {},
	"signing_secret": {},
	"private_key":    {},
}

// RedactValue walks maps/slices and replaces secret plaintext or opaque markers
// with non-sensitive references. Token-like keys never keep raw credential values.
func RedactValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		if redacted, ok := redactSecretMarker(val); ok {
			return redacted
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			if _, sensitive := sensitiveKeys[strings.ToLower(k)]; sensitive {
				out[k] = redactSensitiveValue(item)
				continue
			}
			out[k] = RedactValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = RedactValue(item)
		}
		return out
	default:
		return v
	}
}

func redactSecretMarker(val map[string]any) (string, bool) {
	if len(val) != 1 {
		return "", false
	}
	if raw, ok := val[secretMarkerKey]; ok {
		return formatSecretRef(raw), true
	}
	if raw, ok := val[secretTplMarkerKey]; ok {
		return formatSecretTemplate(raw), true
	}
	return "", false
}

func redactSensitiveValue(v any) any {
	if m, ok := v.(map[string]any); ok {
		if redacted, marker := redactSecretMarker(m); marker {
			return redacted
		}
		if ref := formatSecretRef(m); ref != "<secret:redacted>" {
			return ref
		}
	}
	if s, ok := v.(string); ok && strings.HasPrefix(s, "<secret:") {
		return s
	}
	return "<redacted>"
}

func formatSecretRef(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return "<secret:redacted>"
	}
	ns, _ := m["ns"].(string)
	if ns == "" {
		ns, _ = m["namespace"].(string)
	}
	key, _ := m["key"].(string)
	if key == "" {
		return "<secret:redacted>"
	}
	if ns != "" {
		return fmt.Sprintf("<secret:%s.%s>", ns, key)
	}
	return fmt.Sprintf("<secret:%s>", key)
}

func formatSecretTemplate(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return "<secret:template>"
	}
	tpl, _ := m["template"].(string)
	rawRefs, _ := m["refs"].([]any)
	out := tpl
	for _, rr := range rawRefs {
		out = strings.Replace(out, "{}", formatSecretRef(rr), 1)
	}
	if out == "" {
		return "<secret:template>"
	}
	return out
}

func redactMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	redacted, _ := RedactValue(in).(map[string]any)
	if redacted == nil {
		return map[string]any{}
	}
	return redacted
}
