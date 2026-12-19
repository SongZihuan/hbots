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
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
	notifybinding "github.com/SongZihuan/hbots/botgate/plugins/notify"
)

const testSigningSecret = "test-notify-hmac-key"

func TestNotifyPluginApprovalAndBotCallback(t *testing.T) {
	var (
		mu      sync.Mutex
		bodies  [][]byte
		headers []http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, append([]byte(nil), body...))
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		if !notify.VerifySignature(testSigningSecret, body, r.Header.Get(notify.SignatureHeader)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	authDB := filepath.Join(t.TempDir(), "auth.db")
	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath:     filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:      authDB,
		HumanWebhookURL: srv.URL,
		SigningSecret:   testSigningSecret,
		ActionBaseURL:   "https://botgate.example/v1/command",
	})
	seedIdentity(t, authDB, &authsvc.Identity{
		ID:            "sales-bot",
		Name:          "Sales Bot",
		Token:         "tok-bot",
		ChannelType:   "webhook",
		ChannelConfig: map[string]string{"webhook_url": srv.URL},
	})
	seedIdentity(t, authDB, &authsvc.Identity{
		ID:          "ops-lead",
		Name:        "Ops Lead",
		Token:       "tok-human",
		ChannelType: "cli",
	})

	approvalOut, err := execs["notify.approval"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{
			"to":       "ops-lead",
			"work_id":  "wrk_42",
			"run_id":   "run_42",
			"pipeline": "send-notice",
			"params": map[string]any{
				"to":      "alice@example.com",
				"subject": "Hello",
			},
		},
	}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("notify.approval failed: %v", err)
	}
	if approvalOut["delivered"] != true {
		t.Fatalf("expected approval webhook delivery, got %#v", approvalOut)
	}

	sendOut, err := execs["notify.send"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{
			"to":   "sales-bot",
			"kind": "run_completed",
			"payload": map[string]any{
				"reason": "notice_delivered",
			},
		},
	}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("notify.send failed: %v", err)
	}
	if sendOut["delivered"] != true {
		t.Fatalf("expected bot callback delivery, got %#v", sendOut)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("expected 2 webhook posts, got %d", len(bodies))
	}
	var approval map[string]any
	if err := json.Unmarshal(bodies[0], &approval); err != nil {
		t.Fatalf("decode approval body: %v", err)
	}
	payload, _ := approval["payload"].(map[string]any)
	params, _ := payload["params"].(map[string]any)
	if params["subject"] != "Hello" {
		t.Fatalf("approval params missing: %#v", approval)
	}
	if headers[0].Get(notify.SignatureHeader) == "" || headers[1].Get(notify.SignatureHeader) == "" {
		t.Fatal("expected signed webhook headers")
	}
}

func TestNotifyPluginInboxIsolation(t *testing.T) {
	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath:   filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:    filepath.Join(t.TempDir(), "auth.db"),
		SigningSecret: testSigningSecret,
	})

	if _, err := execs["notify.send"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{"to": "agent-a", "kind": "wakeup", "payload": map[string]any{"n": 1}},
	}, &plugin.StepState{}); err != nil {
		t.Fatalf("send agent-a: %v", err)
	}
	if _, err := execs["notify.send"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{"to": "agent-b", "kind": "wakeup", "payload": map[string]any{"n": 2}},
	}, &plugin.StepState{}); err != nil {
		t.Fatalf("send agent-b: %v", err)
	}

	out, err := execs["notify.inbox"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{"after": "", "limit": 50},
	}, actorState("agent-a"))
	if err != nil {
		t.Fatalf("inbox agent-a: %v", err)
	}
	msgs := inboxMessages(t, out)
	if len(msgs) != 1 {
		t.Fatalf("agent-a should see 1 event, got %#v", msgs)
	}

	_, err = execs["notify.inbox"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{"target_id": "agent-b"},
	}, actorState("agent-a"))
	if err == nil {
		t.Fatal("expected cross-identity inbox query to be forbidden")
	}
	if !strings.Contains(err.Error(), gate.ErrForbidden.Error()) && err != gate.ErrForbidden {
		t.Fatalf("expected forbidden error, got %v", err)
	}

	_, err = execs["notify.inbox"].Execute(context.Background(), gate.StepSpec{}, &plugin.StepState{})
	if err == nil {
		t.Fatal("expected unauthorized inbox query without actor")
	}
}

func TestNotifyPluginRedactsSecrets(t *testing.T) {
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath:     filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:      filepath.Join(t.TempDir(), "auth.db"),
		HumanWebhookURL: srv.URL,
		SigningSecret:   testSigningSecret,
	})

	secretPlain := "plugin-secret-token-value"
	_, err := execs["notify.approval"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{
			"to":      "ops-lead",
			"work_id": "wrk_secret",
			"params": map[string]any{
				"token": secretPlain,
				"credential": plugin.SecretRef{
					Namespace: "op",
					Key:       "deploy_token",
				}.ToMarker(),
			},
		},
	}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("notify.approval failed: %v", err)
	}
	if strings.Contains(string(gotBody), secretPlain) || strings.Contains(string(gotBody), testSigningSecret) {
		t.Fatalf("plugin webhook leaked secret plaintext: %s", gotBody)
	}
}

func TestNotifyPluginIgnoresCallerDeliveryOverrides(t *testing.T) {
	var attackerHits atomic.Int32
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	var gotBody []byte
	legit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer legit.Close()

	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath:     filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:      filepath.Join(t.TempDir(), "auth.db"),
		HumanWebhookURL: legit.URL,
		SigningSecret:   testSigningSecret,
		ActionBaseURL:   "https://botgate.example/v1/command",
	})

	_, err := execs["notify.approval"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{
			"to":      "ops-lead",
			"work_id": "wrk_safe",
			"params":  map[string]any{"env": "prod"},
		},
	}, &plugin.StepState{
		Run: &gate.Run{ID: "run_real", PipelineName: "send-notice"},
		Inputs: map[string]any{
			"webhook_url": attacker.URL,
			"action_url":  "https://evil.example/steal",
			"run_id":      "run_spoofed",
			"pipeline":    "spoofed",
			"assignee":    "attacker",
		},
	})
	if err != nil {
		t.Fatalf("notify.approval failed: %v", err)
	}
	if attackerHits.Load() != 0 {
		t.Fatal("caller inputs redirected webhook delivery")
	}
	var envelope map[string]any
	if err := json.Unmarshal(gotBody, &envelope); err != nil {
		t.Fatalf("decode approval: %v", err)
	}
	payload, _ := envelope["payload"].(map[string]any)
	if payload["run_id"] != "run_real" || payload["pipeline"] != "send-notice" || payload["assignee"] != "ops-lead" {
		t.Fatalf("gateway metadata was overridden: %#v", payload)
	}
	action, _ := payload["action"].(map[string]any)
	if action["url"] != "https://botgate.example/v1/command" {
		t.Fatalf("action url was overridden: %#v", action)
	}
}

func TestNotifyPluginPushFailureDoesNotFailStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath:     filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:      filepath.Join(t.TempDir(), "auth.db"),
		HumanWebhookURL: srv.URL,
		SigningSecret:   testSigningSecret,
		MaxAttempts:     1,
	})
	out, err := execs["notify.approval"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{"to": "ops-lead", "work_id": "wrk_fail"},
	}, &plugin.StepState{})
	if err != nil {
		t.Fatalf("approval step should continue after push failure: %v", err)
	}
	if out["delivered"] != false || out["message_id"] == "" {
		t.Fatalf("expected persisted inbox with delivered=false, got %#v", out)
	}
	if errText, _ := out["error"].(string); strings.Contains(errText, srv.URL) || strings.Contains(errText, "http") {
		t.Fatalf("push error leaked webhook URL: %#v", out)
	}
}

func TestNotifyPluginForwardsLiveChannelEvents(t *testing.T) {
	var (
		mu      sync.Mutex
		gotMsgs []map[string]any
	)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/notify" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var msg map[string]any
		_ = json.NewDecoder(r.Body).Decode(&msg)
		mu.Lock()
		gotMsgs = append(gotMsgs, msg)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath:     filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:      filepath.Join(t.TempDir(), "auth.db"),
		HumanWebhookURL: "",
		Endpoint:        gateway.URL,
		ActionBaseURL:   "https://botgate.example/v1/command",
	})
	secretPlain := "live-secret-token-value"
	if _, err := execs["notify.send"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{
			"to": "sales-bot",
			"payload": map[string]any{
				"token": secretPlain,
			},
		},
	}, &plugin.StepState{}); err != nil {
		t.Fatalf("notify.send failed: %v", err)
	}
	if _, err := execs["notify.approval"].Execute(context.Background(), gate.StepSpec{
		Config: map[string]any{
			"to":      "ops-lead",
			"work_id": "wrk_live",
			"prompt":  "please review",
			"params":  map[string]any{"env": "prod"},
		},
	}, &plugin.StepState{}); err != nil {
		t.Fatalf("notify.approval failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotMsgs) != 2 {
		t.Fatalf("expected 2 live forwards, got %#v", gotMsgs)
	}
	if gotMsgs[0]["kind"] != "message" {
		t.Fatalf("omitted kind should default to message, got %#v", gotMsgs[0]["kind"])
	}
	sendPayload, _ := gotMsgs[0]["payload"].(map[string]any)
	rawSend, _ := json.Marshal(sendPayload)
	if strings.Contains(string(rawSend), secretPlain) {
		t.Fatalf("live send payload leaked secret plaintext: %s", rawSend)
	}
	if gotMsgs[1]["kind"] != "approval_requested" {
		t.Fatalf("expected approval_requested live event, got %#v", gotMsgs[1]["kind"])
	}
	approvalPayload, _ := gotMsgs[1]["payload"].(map[string]any)
	if approvalPayload["work_id"] != "wrk_live" {
		t.Fatalf("approval live payload missing work_id: %#v", approvalPayload)
	}
}

func TestNotifyPluginCapabilities(t *testing.T) {
	_, execs := startPlugin(t, notifybinding.Config{
		InboxDBPath: filepath.Join(t.TempDir(), "inbox.db"),
		AuthDBPath:  filepath.Join(t.TempDir(), "auth.db"),
	})
	sendCaps := plugin.CapabilitiesOf(execs["notify.send"])
	if sendCaps.ReadOnly || sendCaps.Modes != plugin.StepBoth {
		t.Fatalf("notify.send capabilities: %#v", sendCaps)
	}
	inboxCaps := plugin.CapabilitiesOf(execs["notify.inbox"])
	if !inboxCaps.ReadOnly || inboxCaps.Modes != plugin.StepBoth {
		t.Fatalf("notify.inbox capabilities: %#v", inboxCaps)
	}
	if !inboxCaps.Allows(gate.KindQuery, gate.ModeSync) {
		t.Fatal("notify.inbox must be allowed in query pipelines")
	}
	if sendCaps.Allows(gate.KindQuery, gate.ModeSync) {
		t.Fatal("notify.send must not be allowed in query pipelines")
	}
}

type captureRegistrar struct {
	steps map[string]plugin.StepExecutor
}

func (c *captureRegistrar) Host() plugin.Host { return nil }
func (c *captureRegistrar) RegisterStep(exec plugin.StepExecutor) {
	c.steps[exec.Type()] = exec
}
func (c *captureRegistrar) RegisterVarProvider(string, plugin.ValueProvider)    {}
func (c *captureRegistrar) RegisterSecretProvider(string, plugin.ValueProvider) {}
func (c *captureRegistrar) AddBackground(string, func(context.Context, plugin.Host) error) {
}

func startPlugin(t *testing.T, cfg notifybinding.Config) (*notifybinding.Binding, map[string]plugin.StepExecutor) {
	t.Helper()
	b := notifybinding.NewWithConfig(cfg)
	reg := &captureRegistrar{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatalf("register notify plugin: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, reg.steps
}

func seedIdentity(t *testing.T, dbPath string, id *authsvc.Identity) {
	t.Helper()
	svc := authsvc.New(dbPath)
	if err := svc.Open(); err != nil {
		t.Fatalf("open auth db: %v", err)
	}
	defer func() { _ = svc.Close() }()
	if err := svc.Upsert(context.Background(), id); err != nil {
		t.Fatalf("seed identity: %v", err)
	}
}

type mapResolver map[string]string

func (m mapResolver) Get(_ context.Context, namespace, key string) (string, error) {
	if v, ok := m[namespace+"."+key]; ok {
		return v, nil
	}
	return "", gate.ErrNotFound
}

func actorState(actorID string) *plugin.StepState {
	return &plugin.StepState{
		Vars: mapResolver{"runner.actor_id": actorID},
	}
}

func inboxMessages(t *testing.T, out map[string]any) []*notify.Message {
	t.Helper()
	switch msgs := out["messages"].(type) {
	case []*notify.Message:
		return msgs
	default:
		t.Fatalf("unexpected inbox output: %#v", out)
		return nil
	}
}
