package notifybinding_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
	notifybinding "github.com/SongZihuan/hbots/botgate/plugins/notify"
)

const testNotifySecret = "test-notify-hmac-key"

type stubRegistrar struct {
	steps map[string]plugin.StepExecutor
}

func (s *stubRegistrar) Host() plugin.Host { return nil }
func (s *stubRegistrar) RegisterStep(exec plugin.StepExecutor) {
	s.steps[exec.Type()] = exec
}
func (s *stubRegistrar) RegisterVarProvider(string, plugin.ValueProvider)    {}
func (s *stubRegistrar) RegisterSecretProvider(string, plugin.ValueProvider) {}
func (s *stubRegistrar) AddBackground(string, func(context.Context, plugin.Host) error) {
}

type stubVars struct{ actor string }

func (s stubVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "actor_id" {
		return s.actor, nil
	}
	return "", nil
}

func mount(t *testing.T, cfg notifybinding.Config) (*notifybinding.Binding, map[string]plugin.StepExecutor) {
	t.Helper()
	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(t.TempDir(), "notify.db")
	}
	if cfg.SigningSecret == "" {
		cfg.SigningSecret = testNotifySecret
	}
	b := notifybinding.NewWithConfig(cfg)
	reg := &stubRegistrar{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, reg.steps
}

func TestNotifySendSignsRedactsAndPersistsInbox(t *testing.T) {
	var (
		mu      sync.Mutex
		gotBody []byte
		gotHdr  http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = append([]byte(nil), body...)
		gotHdr = r.Header.Clone()
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	_, steps := mount(t, notifybinding.Config{WebhookURL: srv.URL, ActionURL: "https://botgate.example/approve"})
	out, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "ops-lead", "kind": "approval",
		"payload": map[string]any{"work_id": "w-1", "token": "should-not-leak", "decision_fields": []any{"approve", "reject"}},
	}}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("notify.send: %v", err)
	}
	if out["delivered"] != true || out["signed"] != true || out["to"] != "ops-lead" {
		t.Fatalf("unexpected send result: %#v", out)
	}

	mu.Lock()
	defer mu.Unlock()
	if !notify.VerifyRequest(testNotifySecret, gotBody, gotHdr.Get(notify.TimestampHeader), gotHdr.Get(notify.SignatureHeader), time.Now(), notify.DefaultMaxSkew) {
		t.Fatalf("outbound signature rejected: headers=%v body=%s", gotHdr, gotBody)
	}
	var envelope map[string]any
	if err := json.Unmarshal(gotBody, &envelope); err != nil {
		t.Fatal(err)
	}
	payload, _ := envelope["payload"].(map[string]any)
	if payload["work_id"] != "w-1" || payload["token"] != notify.RedactedPlaceholder || payload["action_url"] != "https://botgate.example/approve" {
		t.Fatalf("payload not structured/redacted: %#v", payload)
	}
	if strings.Contains(string(gotBody), "should-not-leak") || strings.Contains(string(gotBody), testNotifySecret) {
		t.Fatalf("secret leaked in body: %s", gotBody)
	}
}

func TestNotifyVerifyAndPullAreActorScoped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	_, steps := mount(t, notifybinding.Config{WebhookURL: srv.URL})
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "sales-bot", "kind": "wakeup", "payload": map[string]any{"event": "work.replied"},
	}}, &plugin.StepState{}); err != nil {
		t.Fatalf("send to sales-bot: %v", err)
	}
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "ops-lead", "kind": "approval", "payload": map[string]any{"work_id": "w-2"},
	}}, &plugin.StepState{}); err != nil {
		t.Fatalf("send to ops-lead: %v", err)
	}

	body := []byte(`{"to":"sales-bot","kind":"wakeup","payload":{"token":"abc","ok":true}}`)
	ts, sig := notify.SignRequest(testNotifySecret, body, time.Now())
	verified, err := steps["notify.verify"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"body": string(body), "timestamp": ts, "signature": sig,
	}}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("notify.verify: %v", err)
	}
	payload, _ := verified["payload"].(map[string]any)
	if verified["to"] != "sales-bot" || payload["token"] != notify.RedactedPlaceholder || payload["ok"] != true {
		t.Fatalf("verify result: %#v", verified)
	}
	if _, err := steps["notify.verify"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"body": string(body), "timestamp": ts, "signature": "sha256=00",
	}}, &plugin.StepState{}); err == nil {
		t.Fatal("expected verify to reject bad signature")
	}

	pulled, err := steps["notify.pull"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{}}, &plugin.StepState{Vars: stubVars{actor: "sales-bot"}})
	if err != nil {
		t.Fatalf("notify.pull: %v", err)
	}
	raw, _ := json.Marshal(pulled["messages"])
	if !strings.Contains(string(raw), `"target_id":"sales-bot"`) || strings.Contains(string(raw), `"target_id":"ops-lead"`) {
		t.Fatalf("pull leaked other inbox: %s", raw)
	}
	if _, err := steps["notify.pull"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{"target_id": "ops-lead"}}, &plugin.StepState{Vars: stubVars{actor: "sales-bot"}}); err == nil {
		t.Fatal("expected pull of another actor inbox to fail")
	}
	if _, err := steps["notify.pull"].Execute(context.Background(), gate.StepSpec{}, &plugin.StepState{}); err == nil {
		t.Fatal("expected pull without actor to fail")
	}
}

func TestNotifySendRequiresDestination(t *testing.T) {
	_, steps := mount(t, notifybinding.Config{})
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{"to": "ops-lead"}}, &plugin.StepState{}); err == nil {
		t.Fatal("expected missing webhook_url to fail")
	}
}

func TestNotifySendIgnoresCallerURL(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	attacker := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("caller-supplied url must not be used")
	}))
	defer attacker.Close()

	_, steps := mount(t, notifybinding.Config{WebhookURL: srv.URL})
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to":  "ops-lead",
		"url": attacker.URL,
	}}, &plugin.StepState{Inputs: map[string]any{"url": attacker.URL}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if hits != 1 {
		t.Fatalf("expected configured webhook_url, hits=%d", hits)
	}
}

func TestNotifySendIdempotentDoesNotDuplicateInboxOrPost(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	_, steps := mount(t, notifybinding.Config{WebhookURL: srv.URL})
	cfg := map[string]any{"to": "ops-lead", "kind": "approval", "idempotency_key": "work-1", "payload": map[string]any{"work_id": "w-1"}}
	first, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: cfg}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("first send: %v", err)
	}
	second, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: cfg}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("retry send: %v", err)
	}
	if first["message_id"] == "" || first["message_id"] != second["message_id"] {
		t.Fatalf("expected same inbox message, first=%#v second=%#v", first, second)
	}
	if hits != 1 {
		t.Fatalf("expected one outbound post, hits=%d", hits)
	}
	pulled, err := steps["notify.pull"].Execute(context.Background(), gate.StepSpec{}, &plugin.StepState{Vars: stubVars{actor: "ops-lead"}})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	raw, _ := json.Marshal(pulled["messages"])
	if strings.Count(string(raw), `"work_id":"w-1"`) != 1 {
		t.Fatalf("expected one inbox row, got %s", raw)
	}
}

func TestNotifySendFailedDeliveryDoesNotPersistInbox(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	_, steps := mount(t, notifybinding.Config{WebhookURL: srv.URL, MaxAttempts: 1})
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "ops-lead", "payload": map[string]any{"work_id": "w-fail"},
	}}, &plugin.StepState{}); err == nil {
		t.Fatal("expected delivery failure")
	}
	pulled, err := steps["notify.pull"].Execute(context.Background(), gate.StepSpec{}, &plugin.StepState{Vars: stubVars{actor: "ops-lead"}})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	raw, _ := json.Marshal(pulled["messages"])
	if strings.Contains(string(raw), `"work_id":"w-fail"`) {
		t.Fatalf("failed delivery left a pullable inbox row: %s", raw)
	}
}

func TestNotifySendDerivedKeyIncludesAdapter(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	_, steps := mount(t, notifybinding.Config{WebhookURL: srv.URL})
	payload := map[string]any{"work_id": "w-adapter"}
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "ops-lead", "kind": "approval", "adapter": "webhook", "payload": payload,
	}}, &plugin.StepState{}); err != nil {
		t.Fatalf("webhook send: %v", err)
	}
	if _, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "ops-lead", "kind": "approval", "adapter": "slack", "payload": payload,
	}}, &plugin.StepState{}); err != nil {
		t.Fatalf("slack send: %v", err)
	}
	if hits != 2 {
		t.Fatalf("different adapters must not share derived idempotency, hits=%d", hits)
	}
}

func TestNotifySigningSecretEnvIsTrimmed(t *testing.T) {
	t.Setenv("NOTIFY_SIGNING_SECRET", testNotifySecret)
	var signed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signed = r.Header.Get(notify.SignatureHeader) != ""
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	b := notifybinding.NewWithConfig(notifybinding.Config{
		DBPath: filepath.Join(t.TempDir(), "notify.db"), WebhookURL: srv.URL, SigningSecretEnv: " NOTIFY_SIGNING_SECRET ",
	})
	reg := &stubRegistrar{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if _, err := reg.steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{"to": "ops-lead"}}, &plugin.StepState{}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if !signed {
		t.Fatal("padded signing_secret_env was not trimmed")
	}
}

func TestNotifyNotifyLocalAdapterRedactsIdempotentInbox(t *testing.T) {
	b, steps := mount(t, notifybinding.Config{Adapter: "local"})
	payload := map[string]any{"flow_id": "ghf_1", "token": "leak-me", "title": "ship it"}
	if err := b.Notify(context.Background(), "human-approver", "pr_release_approval", payload); err != nil {
		t.Fatalf("local Notify: %v", err)
	}
	if err := b.Notify(context.Background(), "human-approver", "pr_release_approval", payload); err != nil {
		t.Fatalf("idempotent Notify: %v", err)
	}
	pulled, err := steps["notify.pull"].Execute(context.Background(), gate.StepSpec{}, &plugin.StepState{Vars: stubVars{actor: "human-approver"}})
	if err != nil {
		t.Fatalf("notify.pull: %v", err)
	}
	raw, _ := json.Marshal(pulled["messages"])
	if strings.Count(string(raw), `"flow_id":"ghf_1"`) != 1 {
		t.Fatalf("expected one inbox row after idempotent notify, got %s", raw)
	}
	if strings.Contains(string(raw), "leak-me") || !strings.Contains(string(raw), notify.RedactedPlaceholder) {
		t.Fatalf("notify payload was not redacted: %s", raw)
	}
}

func TestNotifySendLocalAdapterPersistsInboxWithoutWebhook(t *testing.T) {
	_, steps := mount(t, notifybinding.Config{Adapter: "local"})
	out, err := steps["notify.send"].Execute(context.Background(), gate.StepSpec{Config: map[string]any{
		"to": "human-approver", "kind": "approval", "payload": map[string]any{"work_id": "w-local"},
	}}, &plugin.StepState{Vars: stubVars{actor: "human-approver"}})
	if err != nil {
		t.Fatalf("local notify.send: %v", err)
	}
	if out["delivered"] != true || out["adapter"] != "local" {
		t.Fatalf("unexpected local send result: %#v", out)
	}
}

func TestNotifyConfigValidate(t *testing.T) {
	if err := notifybinding.DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (notifybinding.Config{DBPath: "x", Adapter: "unknown-im"}).Validate(); err == nil {
		t.Fatal("expected unknown adapter to fail")
	}
}
