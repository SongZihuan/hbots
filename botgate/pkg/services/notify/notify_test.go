package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

const testSigningSecret = "test-notify-hmac-key"

func TestNotifyApprovalWebhookDeliversStructuredParams(t *testing.T) {
	var (
		mu       sync.Mutex
		gotBody  []byte
		gotSig   string
		gotHdr   http.Header
		attempts atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = append([]byte(nil), body...)
		gotSig = r.Header.Get(notify.SignatureHeader)
		gotHdr = r.Header.Clone()
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := newTestService(t, notify.Config{
		HumanWebhookURL: srv.URL,
		SigningSecret:   testSigningSecret,
		ActionBaseURL:   "https://botgate.example/v1/command",
	})

	res, err := svc.NotifyApproval(context.Background(), notify.ApprovalNotice{
		To:       "ops-lead",
		WorkID:   "wrk_1001",
		RunID:    "run_2002",
		Pipeline: "send-notice",
		Assignee: "ops-lead",
		Prompt:   "Actor [sales-bot] 申请发送通知",
		Params: map[string]any{
			"to":      "alice@example.com",
			"subject": "Hello",
			"env":     "prod",
		},
		Fields: map[string]string{"decision": "string", "comment": "string"},
	})
	if err != nil {
		t.Fatalf("NotifyApproval failed: %v", err)
	}
	if res == nil || res.MessageID == "" {
		t.Fatalf("expected persisted inbox message, got %#v", res)
	}
	if attempts.Load() != 1 {
		t.Fatalf("expected 1 webhook delivery, got %d", attempts.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	if gotHdr.Get("Content-Type") != "application/json" {
		t.Fatalf("expected json content type, got %q", gotHdr.Get("Content-Type"))
	}
	if !notify.VerifySignature(testSigningSecret, gotBody, gotSig) {
		t.Fatalf("receiver could not verify signature %q", gotSig)
	}

	var envelope map[string]any
	if err := json.Unmarshal(gotBody, &envelope); err != nil {
		t.Fatalf("decode webhook body: %v", err)
	}
	if envelope["kind"] != "approval_requested" {
		t.Fatalf("expected approval_requested kind, got %#v", envelope["kind"])
	}
	payload, _ := envelope["payload"].(map[string]any)
	if payload["work_id"] != "wrk_1001" || payload["run_id"] != "run_2002" || payload["pipeline"] != "send-notice" {
		t.Fatalf("missing gateway-generated ticket identity: %#v", payload)
	}
	params, _ := payload["params"].(map[string]any)
	if params["to"] != "alice@example.com" || params["subject"] != "Hello" || params["env"] != "prod" {
		t.Fatalf("structured approval params missing: %#v", params)
	}
	action, _ := payload["action"].(map[string]any)
	if action["type"] != "work.reply" || action["pipeline"] != "work.reply" || action["work_id"] != "wrk_1001" {
		t.Fatalf("approval action entry missing: %#v", action)
	}
	if action["url"] != "https://botgate.example/v1/command" {
		t.Fatalf("expected action url, got %#v", action["url"])
	}
}

func TestBotCallbackSignatureAndReceiverVerification(t *testing.T) {
	var (
		mu      sync.Mutex
		gotBody []byte
		gotSig  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = append([]byte(nil), body...)
		gotSig = r.Header.Get(notify.SignatureHeader)
		mu.Unlock()
		if !notify.VerifySignature(testSigningSecret, body, r.Header.Get(notify.SignatureHeader)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := newTestService(t, notify.Config{SigningSecret: testSigningSecret})
	res, err := svc.Send(context.Background(), notify.Notice{
		To:   "sales-bot",
		Kind: "run_completed",
		Payload: map[string]any{
			"reason": "notice_delivered",
		},
		Recipient: notify.Recipient{
			ID:          "sales-bot",
			ChannelType: "webhook",
			WebhookURL:  srv.URL,
		},
	})
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if res == nil || !res.Delivered {
		t.Fatalf("expected delivered callback, got %#v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotSig == "" || !strings.HasPrefix(gotSig, "sha256=") {
		t.Fatalf("expected X-BotGate-Signature sha256 header, got %q", gotSig)
	}
	if !notify.VerifySignature(testSigningSecret, gotBody, gotSig) {
		t.Fatalf("receiver verification failed for signature %q", gotSig)
	}
	if notify.VerifySignature("wrong-secret", gotBody, gotSig) {
		t.Fatalf("signature unexpectedly verified with the wrong secret")
	}

	var envelope map[string]any
	if err := json.Unmarshal(gotBody, &envelope); err != nil {
		t.Fatalf("decode callback body: %v", err)
	}
	if envelope["to"] != "sales-bot" || envelope["kind"] != "run_completed" {
		t.Fatalf("unexpected callback envelope: %#v", envelope)
	}
}

func TestOutboundDeliveryRetriesUntilSuccess(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := newTestService(t, notify.Config{
		SigningSecret:  testSigningSecret,
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
	})
	res, err := svc.Send(context.Background(), notify.Notice{
		To:   "sales-bot",
		Kind: "wakeup",
		Recipient: notify.Recipient{
			ID:         "sales-bot",
			WebhookURL: srv.URL,
		},
	})
	if err != nil {
		t.Fatalf("Send failed after retries: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 delivery attempts, got %d", attempts.Load())
	}
	if res.Attempts != 3 || !res.Delivered {
		t.Fatalf("unexpected retry result: %#v", res)
	}
}

func TestOutboundDeliveryStopsAfterRetryLimit(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	svc := newTestService(t, notify.Config{
		SigningSecret:  testSigningSecret,
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
	})
	_, err := svc.Send(context.Background(), notify.Notice{
		To:   "sales-bot",
		Kind: "wakeup",
		Recipient: notify.Recipient{
			ID:         "sales-bot",
			WebhookURL: srv.URL,
		},
	})
	if err == nil {
		t.Fatal("expected delivery failure after retry limit")
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts before giving up, got %d", attempts.Load())
	}
}

func TestInboxCursorPullAndIdentityIsolation(t *testing.T) {
	svc := newTestService(t, notify.Config{SigningSecret: testSigningSecret})
	ctx := context.Background()

	first, err := svc.Send(ctx, notify.Notice{To: "agent-a", Kind: "wakeup", Payload: map[string]any{"n": 1}})
	if err != nil {
		t.Fatalf("send agent-a first: %v", err)
	}
	if _, err := svc.Send(ctx, notify.Notice{To: "agent-b", Kind: "wakeup", Payload: map[string]any{"n": 2}}); err != nil {
		t.Fatalf("send agent-b: %v", err)
	}
	second, err := svc.Send(ctx, notify.Notice{To: "agent-a", Kind: "wakeup", Payload: map[string]any{"n": 3}})
	if err != nil {
		t.Fatalf("send agent-a second: %v", err)
	}

	allA, err := svc.QueryInbox(ctx, "agent-a", "", 50)
	if err != nil {
		t.Fatalf("query agent-a: %v", err)
	}
	if len(allA) != 2 {
		t.Fatalf("agent-a should only see own events, got %d", len(allA))
	}
	for _, msg := range allA {
		if msg.TargetID != "agent-a" {
			t.Fatalf("cross-identity leak: %#v", msg)
		}
	}

	afterFirst, err := svc.QueryInbox(ctx, "agent-a", first.MessageID, 50)
	if err != nil {
		t.Fatalf("cursor query: %v", err)
	}
	if len(afterFirst) != 1 || afterFirst[0].ID != second.MessageID {
		t.Fatalf("cursor pull mismatch: %#v", afterFirst)
	}

	allB, err := svc.QueryInbox(ctx, "agent-b", "", 50)
	if err != nil {
		t.Fatalf("query agent-b: %v", err)
	}
	if len(allB) != 1 || allB[0].TargetID != "agent-b" {
		t.Fatalf("agent-b isolation failed: %#v", allB)
	}

	if _, err := svc.QueryInbox(ctx, "", "", 50); err == nil {
		t.Fatal("expected unauthorized inbox query without identity")
	} else if err != gate.ErrUnauthorized && !strings.Contains(err.Error(), gate.ErrUnauthorized.Error()) {
		t.Fatalf("expected unauthorized error, got %v", err)
	}
}

func TestNotificationPayloadNeverContainsSecretPlaintext(t *testing.T) {
	var logBuf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(orig)

	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := newTestService(t, notify.Config{
		SigningSecret:   testSigningSecret,
		HumanWebhookURL: srv.URL,
	})

	secretPlain := "super-secret-token-value"
	_, err := svc.NotifyApproval(context.Background(), notify.ApprovalNotice{
		To:       "ops-lead",
		WorkID:   "wrk_secret",
		RunID:    "run_secret",
		Pipeline: "deploy",
		Assignee: "ops-lead",
		Params: map[string]any{
			"target": "prod",
			"token":  secretPlain,
			"credential": map[string]any{
				"$botgate_secret": map[string]any{"ns": "op", "key": "deploy_token"},
			},
			"api_key": secretPlain,
		},
		Recipient: notify.Recipient{
			ID:         "ops-lead",
			WebhookURL: srv.URL,
		},
	})
	if err != nil {
		t.Fatalf("NotifyApproval failed: %v", err)
	}

	body := string(gotBody)
	if strings.Contains(body, secretPlain) {
		t.Fatalf("webhook body leaked secret plaintext: %s", body)
	}
	if strings.Contains(body, testSigningSecret) {
		t.Fatalf("webhook body leaked signing secret: %s", body)
	}
	if !strings.Contains(body, "<secret:op.deploy_token>") && !strings.Contains(body, "deploy_token") {
		t.Fatalf("expected secret reference to remain, body=%s", body)
	}

	msgs, err := svc.QueryInbox(context.Background(), "ops-lead", "", 10)
	if err != nil {
		t.Fatalf("query inbox: %v", err)
	}
	raw, _ := json.Marshal(msgs)
	if strings.Contains(string(raw), secretPlain) || strings.Contains(string(raw), testSigningSecret) {
		t.Fatalf("inbox payload leaked secret plaintext: %s", raw)
	}
	if strings.Contains(logBuf.String(), secretPlain) || strings.Contains(logBuf.String(), testSigningSecret) {
		t.Fatalf("logs leaked secret plaintext: %s", logBuf.String())
	}
}

func TestRedirectedWebhookIsNotCountedAsDelivered(t *testing.T) {
	var hits atomic.Int32
	var redirected atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/hook", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/dropped", http.StatusFound)
	})
	mux.HandleFunc("/dropped", func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	svc := newTestService(t, notify.Config{
		SigningSecret: testSigningSecret,
		MaxAttempts:   1,
	})
	_, err := svc.Send(context.Background(), notify.Notice{
		To:   "sales-bot",
		Kind: "wakeup",
		Recipient: notify.Recipient{
			ID:         "sales-bot",
			WebhookURL: srv.URL + "/hook",
		},
	})
	if err == nil {
		t.Fatal("expected redirect to fail delivery")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected original POST once, got %d", hits.Load())
	}
	if redirected.Load() {
		t.Fatal("redirect target must not be treated as a successful delivery")
	}
}

func TestConcurrentInboxWritersKeepCursorOrder(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "inbox.db")
	a := newTestService(t, notify.Config{InboxDBPath: dbPath})
	b := newTestService(t, notify.Config{InboxDBPath: dbPath})

	const n = 20
	errCh := make(chan error, n*2)
	for i := 0; i < n; i++ {
		go func() {
			_, err := a.Send(context.Background(), notify.Notice{To: "agent-a", Kind: "wakeup", Payload: map[string]any{"src": "a"}})
			errCh <- err
		}()
		go func() {
			_, err := b.Send(context.Background(), notify.Notice{To: "agent-a", Kind: "wakeup", Payload: map[string]any{"src": "b"}})
			errCh <- err
		}()
	}
	for i := 0; i < n*2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent send failed: %v", err)
		}
	}

	msgs, err := a.QueryInbox(context.Background(), "agent-a", "", 100)
	if err != nil {
		t.Fatalf("query inbox: %v", err)
	}
	if len(msgs) != n*2 {
		t.Fatalf("expected %d messages, got %d", n*2, len(msgs))
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i].ID <= msgs[i-1].ID {
			t.Fatalf("cursor order broken at %d: %s then %s", i, msgs[i-1].ID, msgs[i].ID)
		}
	}
	afterFirst, err := a.QueryInbox(context.Background(), "agent-a", msgs[0].ID, 100)
	if err != nil {
		t.Fatalf("cursor query: %v", err)
	}
	if len(afterFirst) != n*2-1 {
		t.Fatalf("cursor skipped messages: got %d", len(afterFirst))
	}
}

func TestReservedAdaptersAreRegistered(t *testing.T) {
	svc := newTestService(t, notify.Config{})
	for _, name := range []string{"webhook", "dingtalk", "feishu", "slack"} {
		if !svc.HasAdapter(name) {
			t.Fatalf("expected reserved adapter %q", name)
		}
	}
}

func newTestService(t *testing.T, cfg notify.Config) *notify.Service {
	t.Helper()
	if cfg.InboxDBPath == "" {
		cfg.InboxDBPath = filepath.Join(t.TempDir(), "inbox.db")
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.InitialBackoff == 0 {
		cfg.InitialBackoff = time.Millisecond
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }
	}
	svc := notify.New(cfg)
	if err := svc.Open(); err != nil {
		t.Fatalf("open notify service: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}
