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

func TestRedactSensitiveMapDoesNotTreatCredentialKeyAsSecretRef(t *testing.T) {
	got := notify.RedactMap(map[string]any{
		"token": map[string]any{
			"key":   "tok_live_example",
			"extra": "should-not-leak",
		},
		"secret": map[string]any{
			"$botgate_secret": map[string]any{"ns": "prod", "key": "bot_token"},
		},
	})
	if got["token"] != notify.RedactedPlaceholder {
		t.Fatalf("credential object leaked as %#v", got["token"])
	}
	if got["secret"] != "<secret:prod.bot_token>" {
		t.Fatalf("strict marker not preserved: %#v", got["secret"])
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "tok_live_example") || strings.Contains(string(raw), "should-not-leak") {
		t.Fatalf("credential plaintext leaked: %s", raw)
	}
}

func TestRedactValueWalksTypedContainersAndStructs(t *testing.T) {
	type creds struct {
		AccessToken string `json:"access_token"`
		Note        string `json:"note"`
	}
	in := map[string]any{
		"headers": map[string]string{
			"Authorization": "Bearer tok_live_example",
			"X-Trace":       "t-1",
		},
		"items": []map[string]any{
			{"api_key": "ak_example", "ok": true},
		},
		"nested": map[string]map[string]any{
			"auth": {"password": "hunter2", "user": "alice"},
		},
		"creds": creds{AccessToken: "tok_live_example", Note: "visible"},
	}

	raw, err := json.Marshal(notify.RedactValue(in))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, leak := range []string{"tok_live_example", "ak_example", "hunter2"} {
		if strings.Contains(body, leak) {
			t.Fatalf("typed container leaked %q in %s", leak, body)
		}
	}
	if !strings.Contains(body, "t-1") || !strings.Contains(body, "alice") || !strings.Contains(body, "visible") {
		t.Fatalf("public fields lost: %s", body)
	}
}

func TestRedactTreatsHyphenAndUnderscoreAsEquivalent(t *testing.T) {
	got := notify.RedactMap(map[string]any{
		"Access-Token": "tok_live_example",
		"Api-Key":      "ak_example",
		"Private-Key":  "pk_example",
		"work_id":      "w-1",
	})
	for _, key := range []string{"Access-Token", "Api-Key", "Private-Key"} {
		if got[key] != notify.RedactedPlaceholder {
			t.Fatalf("%s not redacted: %#v", key, got[key])
		}
	}
	if got["work_id"] != "w-1" {
		t.Fatalf("public field mutated: %#v", got["work_id"])
	}

	headers := notify.RedactHeaders(map[string]string{
		"Access-Token": "tok_live_example",
		"Api-Key":      "ak_example",
		"Private-Key":  "pk_example",
		"X-Request-Id": "req-1",
	})
	for _, key := range []string{"Access-Token", "Api-Key", "Private-Key"} {
		if headers[key] != notify.RedactedPlaceholder {
			t.Fatalf("header %s not redacted: %#v", key, headers[key])
		}
	}
	if headers["X-Request-Id"] != "req-1" {
		t.Fatalf("safe header mutated: %#v", headers["X-Request-Id"])
	}
}

func TestRedactMapKeepsMarkerOnlyPayloadVisible(t *testing.T) {
	got := notify.RedactMap(map[string]any{
		"$botgate_secret": map[string]any{"ns": "prod", "key": "github_token"},
	})
	if got[notify.RedactedPayloadKey] != "<secret:prod.github_token>" {
		t.Fatalf("marker-only payload = %#v, want {$redacted: <secret:prod.github_token>}", got)
	}

	tpl := notify.RedactMap(map[string]any{
		"$botgate_secret_tpl": map[string]any{
			"template": "Bearer {}",
			"refs":     []any{map[string]any{"key": "api"}},
		},
	})
	if tpl[notify.RedactedPayloadKey] != "Bearer <secret:api>" {
		t.Fatalf("template-only payload = %#v", tpl)
	}

	env := notify.Envelope(notify.Message{
		To: "bot-1",
		Payload: map[string]any{
			"$botgate_secret": map[string]any{"key": "bot_token"},
		},
	})
	payload := env["payload"].(map[string]any)
	if payload[notify.RedactedPayloadKey] != "<secret:bot_token>" {
		t.Fatalf("envelope marker payload = %#v", payload)
	}
}

func TestRedactValuePreservesLargeIntegers(t *testing.T) {
	const bigID = int64(9007199254740993) // 2^53 + 1
	const nanoTS = int64(1700000000000000001)
	in := map[string]any{
		"id":     bigID,
		"ts":     nanoTS,
		"num":    json.Number("9007199254740993"),
		"raw":    json.RawMessage(`{"seq":9007199254740993}`),
		"nested": map[string]any{"run_id": bigID},
	}
	raw, err := json.Marshal(notify.RedactValue(in))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{"9007199254740993", "1700000000000000001"} {
		if !strings.Contains(body, want) {
			t.Fatalf("large integer lost precision, body=%s", body)
		}
	}
	if strings.Contains(body, "9007199254740992") {
		t.Fatalf("float64 rounding detected: %s", body)
	}
}

func TestBuildBodyRejectsUnserializablePayloadWithoutPlaceholder(t *testing.T) {
	payload := map[string]any{
		"token": "tok_live_example",
		"ch":    make(chan int),
		"ok":    true,
	}
	got := notify.RedactMap(payload)
	if _, wrapped := got[notify.RedactedPayloadKey]; wrapped {
		t.Fatalf("unserializable payload wrapped as placeholder: %#v", got)
	}
	if got["token"] != notify.RedactedPlaceholder || got["ok"] != true {
		t.Fatalf("other fields not redacted safely: %#v", got)
	}
	if _, err := json.Marshal(got); err == nil {
		t.Fatal("expected marshal error for unserializable field")
	}

	ad, err := notify.LookupAdapter("webhook")
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := ad.BuildBody(notify.Envelope(notify.Message{
		To:      "bot-1",
		Kind:    "bot.callback",
		Payload: payload,
	}))
	if err == nil {
		t.Fatalf("BuildBody succeeded with placeholder body %s", body)
	}
	if strings.Contains(string(body), "tok_live_example") {
		t.Fatalf("error path leaked token: %s", body)
	}
}

func TestRedactMapStopsOnCyclicPayload(t *testing.T) {
	payload := map[string]any{"token": "tok_live_example", "ok": true}
	payload["self"] = payload
	got := notify.RedactMap(payload)
	if got["token"] != notify.RedactedPlaceholder || got["ok"] != true {
		t.Fatalf("cyclic payload not redacted safely: %#v", got)
	}
	ad, err := notify.LookupAdapter("webhook")
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := ad.BuildBody(notify.Envelope(notify.Message{
		To: "bot-1", Kind: "bot.callback", Payload: payload,
	}))
	if err == nil {
		t.Fatalf("BuildBody succeeded on cyclic payload: %s", body)
	}
}

func TestFormatSecretTemplateAcceptsTypedRefSlice(t *testing.T) {
	got := notify.RedactMap(map[string]any{
		"$botgate_secret_tpl": map[string]any{
			"template": "Bearer {}",
			"refs":     []map[string]any{{"ns": "prod", "key": "api"}},
		},
	})
	if got[notify.RedactedPayloadKey] != "Bearer <secret:prod.api>" {
		t.Fatalf("typed template refs ignored: %#v", got)
	}
}
