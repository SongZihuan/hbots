package notify_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

func TestLookupAdapterNormalizesAliasesAndRejectsUnknown(t *testing.T) {
	cases := map[string]string{
		"":         notify.AdapterWebhook,
		"HTTP":     notify.AdapterWebhook,
		"sse":      notify.AdapterWebhook,
		"webhook":  notify.AdapterWebhook,
		"dingding": notify.AdapterDingTalk,
		"lark":     notify.AdapterFeishu,
		"Slack":    notify.AdapterSlack,
	}
	for in, want := range cases {
		ad, err := notify.LookupAdapter(in)
		if err != nil {
			t.Fatalf("LookupAdapter(%q): %v", in, err)
		}
		if ad.Name() != want {
			t.Fatalf("LookupAdapter(%q) = %q, want %q", in, ad.Name(), want)
		}
	}
	if _, err := notify.LookupAdapter("unknown-im"); err == nil {
		t.Fatal("expected error for unknown adapter")
	}
}

func TestDefaultAdaptersBuildWebhookAndIMBodies(t *testing.T) {
	msg := notify.Message{
		To:   "alice",
		Kind: "approval",
		Payload: map[string]any{
			"work_id": "w-9",
			"token":   "tok_live_example",
			"action":  map[string]any{"url": "https://example.test/approve/w-9"},
		},
	}
	env := notify.Envelope(msg)
	if env["kind"] != "approval" || env["to"] != "alice" {
		t.Fatalf("unexpected envelope: %#v", env)
	}

	webhook, err := notify.LookupAdapter("webhook")
	if err != nil {
		t.Fatal(err)
	}
	body, ctype, err := webhook.BuildBody(env)
	if err != nil {
		t.Fatal(err)
	}
	if ctype != "application/json" {
		t.Fatalf("content type = %q", ctype)
	}
	if strings.Contains(string(body), "tok_live_example") {
		t.Fatalf("webhook body leaked token: %s", body)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	payload := decoded["payload"].(map[string]any)
	if payload["work_id"] != "w-9" || payload["token"] != notify.RedactedPlaceholder {
		t.Fatalf("unexpected webhook payload: %#v", payload)
	}

	for _, name := range []string{notify.AdapterDingTalk, notify.AdapterFeishu, notify.AdapterSlack} {
		ad, err := notify.LookupAdapter(name)
		if err != nil {
			t.Fatal(err)
		}
		raw, _, err := ad.BuildBody(env)
		if err != nil {
			t.Fatalf("%s BuildBody: %v", name, err)
		}
		if strings.Contains(string(raw), "tok_live_example") {
			t.Fatalf("%s body leaked token: %s", name, raw)
		}
		if !strings.Contains(string(raw), "w-9") || !strings.Contains(string(raw), "https://example.test/approve/w-9") {
			t.Fatalf("%s body missing structured payload or action entry: %s", name, raw)
		}
	}
}

func TestEnvelopeDefaultsKindAndRedactsPayload(t *testing.T) {
	env := notify.Envelope(notify.Message{
		To:      "bot-1",
		Payload: map[string]any{"authorization": "Bearer tok_live_example", "event": "work.approved"},
	})
	if env["kind"] != "message" {
		t.Fatalf("default kind = %#v", env["kind"])
	}
	payload := env["payload"].(map[string]any)
	if payload["authorization"] != notify.RedactedPlaceholder || payload["event"] != "work.approved" {
		t.Fatalf("callback payload not redacted: %#v", payload)
	}
}

func TestWebhookAdapterRedactsUntrustedEnvelopeBeforeBuild(t *testing.T) {
	ad, err := notify.LookupAdapter("http")
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := ad.BuildBody(map[string]any{
		"to":   "bot-1",
		"kind": "bot.callback",
		"payload": map[string]any{
			"cookie": "sid=abc",
			"event":  "run.wakeup",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "sid=abc") {
		t.Fatalf("untrusted envelope leaked cookie: %s", body)
	}
	req := notify.DeliveryRequest{URL: "https://example.test/hooks/bot", Adapter: ad.Name()}
	res := notify.DeliveryResult{StatusCode: 202, Adapter: ad.Name(), Signed: true}
	if req.Adapter != notify.AdapterWebhook || res.StatusCode != 202 || !res.Signed {
		t.Fatalf("unexpected delivery types: req=%#v res=%#v", req, res)
	}
}
