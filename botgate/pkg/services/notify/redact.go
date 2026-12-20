package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	RedactedPlaceholder = "[REDACTED]"
	RedactedPayloadKey  = "$redacted"
	secretMarkerKey     = "$botgate_secret"
	secretTplMarkerKey  = "$botgate_secret_tpl"
)

var sensitiveKeys = map[string]struct{}{
	"token": {}, "secret": {}, "password": {}, "api_key": {}, "apikey": {},
	"authorization": {}, "access_token": {}, "refresh_token": {},
	"signing_secret": {}, "private_key": {}, "cookie": {}, "set_cookie": {},
	"x_api_key": {},
}

func RedactValue(v any) any {
	if decoded, ok := decodeUseNumber(v); ok {
		v = decoded
	}
	switch val := v.(type) {
	case map[string]any:
		if redacted, ok := redactSecretMarker(val); ok {
			return redacted
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveKey(k) {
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
	if in == nil {
		return map[string]any{}
	}
	if marker, ok := redactSecretMarker(in); ok {
		return map[string]any{RedactedPayloadKey: marker}
	}
	redacted, _ := RedactValue(in).(map[string]any)
	if redacted == nil {
		return in
	}
	return redacted
}
func RedactHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if isSensitiveKey(k) {
			out[k] = RedactedPlaceholder
			continue
		}
		out[k] = v
	}
	return out
}
func isSensitiveKey(key string) bool {
	_, ok := sensitiveKeys[strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "-", "_")]
	return ok
}
func decodeUseNumber(v any) (any, bool) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded any
	return decoded, dec.Decode(&decoded) == nil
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
	if m, ok := asMap(v); ok {
		if redacted, marker := redactSecretMarker(m); marker {
			return redacted
		}
	}
	if s, ok := v.(string); ok && strings.HasPrefix(s, "<secret:") {
		return s
	}
	return RedactedPlaceholder
}
func asMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	decoded, ok := decodeUseNumber(v)
	m, isMap := decoded.(map[string]any)
	return m, ok && isMap
}

func formatSecretRef(raw any) string {
	m, ok := asMap(raw)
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
	m, ok := asMap(raw)
	if !ok {
		return "<secret:template>"
	}
	out, _ := m["template"].(string)
	refs, _ := m["refs"].([]any)
	for _, rr := range refs {
		out = strings.Replace(out, "{}", formatSecretRef(rr), 1)
	}
	if out == "" {
		return "<secret:template>"
	}
	return out
}
