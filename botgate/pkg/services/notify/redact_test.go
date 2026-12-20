package notify_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

func TestRedactValueMasksSensitiveKeysAndKeepsPublicFields(t *testing.T) {
	in := map[string]any{
		"work_id": "w-1",
		"token":   "tok_live_example",
		"Secret":  "s3cr3t",
		"nested": map[string]any{
			"password":      "hunter2",
			"api_key":       "ak_example",
			"Authorization": "Bearer tok_live_example",
			"cookie":        "sid=abc",
			"note":          "visible",
		},
		"items": []any{
			map[string]any{"refresh_token": "rt_example", "ok": true},
		},
	}

	got, ok := notify.RedactValue(in).(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %#v", notify.RedactValue(in))
	}
	if got["work_id"] != "w-1" {
		t.Fatalf("public field mutated: %#v", got["work_id"])
	}
	if got["token"] != notify.RedactedPlaceholder || got["Secret"] != notify.RedactedPlaceholder {
		t.Fatalf("sensitive top-level fields not redacted: %#v", got)
	}
	nested := got["nested"].(map[string]any)
	for _, key := range []string{"password", "api_key", "Authorization", "cookie"} {
		if nested[key] != notify.RedactedPlaceholder {
			t.Fatalf("nested %s not redacted: %#v", key, nested[key])
		}
	}
	if nested["note"] != "visible" {
		t.Fatalf("non-sensitive nested field mutated: %#v", nested["note"])
	}
	item := got["items"].([]any)[0].(map[string]any)
	if item["refresh_token"] != notify.RedactedPlaceholder || item["ok"] != true {
		t.Fatalf("slice item not redacted correctly: %#v", item)
	}
	if in["token"] != "tok_live_example" {
		t.Fatal("RedactValue must not mutate the input map")
	}
}

func TestRedactValueTurnsSecretMarkersIntoReferences(t *testing.T) {
	in := map[string]any{
		"plain": map[string]any{
			"$botgate_secret": map[string]any{"ns": "prod", "key": "github_token"},
		},
		"token": map[string]any{
			"$botgate_secret": map[string]any{"key": "bot_token"},
		},
		"tpl": map[string]any{
			"$botgate_secret_tpl": map[string]any{
				"template": "Bearer {}",
				"refs":     []any{map[string]any{"ns": "prod", "key": "api"}},
			},
		},
		"already": "<secret:prod.github_token>",
	}

	got := notify.RedactMap(in)
	if got["plain"] != "<secret:prod.github_token>" {
		t.Fatalf("marker not converted: %#v", got["plain"])
	}
	if got["token"] != "<secret:bot_token>" {
		t.Fatalf("sensitive marker not converted to ref: %#v", got["token"])
	}
	if got["tpl"] != "Bearer <secret:prod.api>" {
		t.Fatalf("template marker not converted: %#v", got["tpl"])
	}
	if got["already"] != "<secret:prod.github_token>" {
		t.Fatalf("existing redacted ref mutated: %#v", got["already"])
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "github_token_plain") {
		t.Fatalf("unexpected plaintext in %s", raw)
	}
}

func TestRedactHeadersMasksAuthorizationAndCookie(t *testing.T) {
	got := notify.RedactHeaders(map[string]string{
		"Authorization": "Bearer tok_live_example",
		"Cookie":        "sid=abc; theme=dark",
		"Set-Cookie":    "sid=abc; HttpOnly",
		"X-Api-Key":     "ak_example",
		"Content-Type":  "application/json",
		"X-Request-Id":  "req-1",
	})
	if got["Authorization"] != notify.RedactedPlaceholder {
		t.Fatalf("Authorization leaked: %#v", got["Authorization"])
	}
	if got["Cookie"] != notify.RedactedPlaceholder || got["Set-Cookie"] != notify.RedactedPlaceholder {
		t.Fatalf("cookie headers leaked: %#v", got)
	}
	if got["X-Api-Key"] != notify.RedactedPlaceholder {
		t.Fatalf("X-Api-Key leaked: %#v", got["X-Api-Key"])
	}
	if got["Content-Type"] != "application/json" || got["X-Request-Id"] != "req-1" {
		t.Fatalf("safe headers mutated: %#v", got)
	}
}

func TestRedactMapNilReturnsEmptyMap(t *testing.T) {
	got := notify.RedactMap(nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("expected empty map, got %#v", got)
	}
}
