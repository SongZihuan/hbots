package notify

import (
	"fmt"
	"strings"
)

const (
	RedactedPlaceholder = "<redacted>"
	secretMarkerKey     = "$botgate_secret"
	secretTplMarkerKey  = "$botgate_secret_tpl"
)

var sensitiveKeys = map[string]struct{}{
	"token": {}, "secret": {}, "password": {}, "api_key": {}, "apikey": {},
	"authorization": {}, "access_token": {}, "refresh_token": {},
	"signing_secret": {}, "private_key": {}, "cookie": {}, "set-cookie": {},
	"set_cookie": {}, "x-api-key": {}, "x_api_key": {},
}

// RedactValue walks maps/slices and replaces secret plaintext or opaque markers.
func RedactValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		if redacted, ok := redactSecretMarker(val); ok {
			return redacted
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			if _, sensitive := sensitiveKeys[strings.ToLower(strings.TrimSpace(k))]; sensitive {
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

func RedactMap(in map[string]any) map[string]any {
	if redacted, ok := RedactValue(in).(map[string]any); ok && redacted != nil {
		return redacted
	}
	return map[string]any{}
}

func RedactHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if _, sensitive := sensitiveKeys[strings.ToLower(strings.TrimSpace(k))]; sensitive {
			out[k] = RedactedPlaceholder
			continue
		}
		out[k] = v
	}
	return out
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
	return RedactedPlaceholder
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
		key = ns + "." + key
	}
	return fmt.Sprintf("<secret:%s>", key)
}

func formatSecretTemplate(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return "<secret:template>"
	}
	tpl, _ := m["template"].(string)
	out := tpl
	rawRefs, _ := m["refs"].([]any)
	for _, rr := range rawRefs {
		out = strings.Replace(out, "{}", formatSecretRef(rr), 1)
	}
	if out == "" {
		return "<secret:template>"
	}
	return out
}
