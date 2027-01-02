package service_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	notify "github.com/SongZihuan/hbots/notify/internal/service"
)

const placeholderToken = "tg-bot-token-PLACEHOLDER-SECRET"

type leakTransport struct{}

func (leakTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("Post %q: dial tcp: connection refused", req.URL.String())
}

func TestWebhookSecretPlaceholderDeliveryAndRedaction(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotSig, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath, gotSig, gotBody = r.URL.Path, r.Header.Get("webhook-signature"), string(body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	svc, path := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	rawURL := srv.URL + "/bot{secret}/send"
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "ph", Target: "*", URL: rawURL, Secret: placeholderToken, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var storedURL string
	if err := db.QueryRow(`SELECT url FROM webhooks WHERE id='ph'`).Scan(&storedURL); err != nil {
		t.Fatal(err)
	}
	if storedURL != rawURL || strings.Contains(storedURL, placeholderToken) {
		t.Fatalf("stored url = %q", storedURL)
	}
	info, err := svc.GetWebhook(ctx, "ph")
	if err != nil || info.URL != rawURL || strings.Contains(info.URL, placeholderToken) {
		t.Fatalf("get = %+v err=%v", info, err)
	}
	list, err := svc.ListWebhooks(ctx)
	if err != nil || len(list) != 1 || list[0].URL != rawURL || strings.Contains(fmt.Sprintf("%+v", list), placeholderToken) {
		t.Fatalf("list = %+v err=%v", list, err)
	}

	if err := svc.TestWebhook(ctx, "ph"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	pathOK, sig, body := gotPath, gotSig, gotBody
	mu.Unlock()
	if pathOK != "/bot"+placeholderToken+"/send" {
		t.Fatalf("delivered path = %q", pathOK)
	}
	if sig != "" {
		t.Fatalf("placeholder webhook sent signature %q", sig)
	}
	if !strings.Contains(body, "webhook.test") {
		t.Fatalf("default json body = %s", body)
	}
}

func TestWebhookSecretPlaceholderRequiresSecretAndSkipsStandardFormat(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "x", Target: "*", URL: "https://example.com/bot{secret}/send"}); err == nil || !strings.Contains(err.Error(), "{secret}") {
		t.Fatalf("missing secret err = %v", err)
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "x", Target: "*", URL: "https://example.com/bot{secret}/send", Secret: placeholderToken}); err != nil {
		t.Fatalf("placeholder secret rejected: %v", err)
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "x", Target: "*", URL: "https://example.com/bot{secret}/send", ClearSecret: true}); err == nil || !strings.Contains(err.Error(), "{secret}") {
		t.Fatalf("clear secret with placeholder err = %v", err)
	}
}

func TestWebhookSecretPlaceholderRedactsNetworkErrors(t *testing.T) {
	var mu sync.Mutex
	var failures []notify.WebhookFailure
	svc, _ := openNotify(t, notify.Config{
		WebhookKey: testKey, WebhookMaxRetries: 0, HTTPClient: &http.Client{Transport: leakTransport{}},
		OnWebhookError: func(f notify.WebhookFailure) {
			mu.Lock()
			failures = append(failures, f)
			mu.Unlock()
		},
	})
	ctx := context.Background()
	rawURL := "https://example.com/bot{secret}/send"
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "ph", Target: "*", URL: rawURL, Secret: placeholderToken, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	err := svc.TestWebhook(ctx, "ph")
	if err == nil {
		t.Fatal("expected network error")
	}
	if strings.Contains(err.Error(), placeholderToken) || !strings.Contains(err.Error(), "{secret}") {
		t.Fatalf("test error leaked secret: %v", err)
	}

	runSvc(t, svc)
	if err := svc.Notify(ctx, "user:x", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(failures) == 1
	})
	mu.Lock()
	got := failures[0]
	mu.Unlock()
	if got.URL != rawURL || strings.Contains(got.URL, placeholderToken) || strings.Contains(got.Error, placeholderToken) || !strings.Contains(got.Error, "{secret}") {
		t.Fatalf("failure leaked secret: %+v", got)
	}
}

func TestWebhookTelegramFormatSendsChatTextAndKeyboard(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	kb := json.RawMessage(`[[{"text":"Open","url":"https://example.com"}]]`)
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "tg", Target: "*", URL: srv.URL + "/bot{secret}/sendMessage", Secret: placeholderToken,
		Format: "telegram", TelegramChatID: "12345", TelegramKeyboard: kb, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(ctx, "tg"); err != nil {
		t.Fatal(err)
	}

	runSvc(t, svc)
	if err := svc.Notify(ctx, "user:x", "notice", map[string]any{"text": "hello"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(bodies) >= 2
	})

	plain, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	if _, err := plain.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "tg2", Target: "*", URL: srv.URL + "/plain", Format: "telegram", TelegramChatID: "99", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := plain.TestWebhook(ctx, "tg2"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if paths[0] != "/bot"+placeholderToken+"/sendMessage" {
		t.Fatalf("telegram path = %q", paths[0])
	}
	if bodies[0]["chat_id"] != "12345" || bodies[0]["text"] != "webhook.test" {
		t.Fatalf("test body = %#v", bodies[0])
	}
	markup, _ := bodies[0]["reply_markup"].(map[string]any)
	if markup == nil || markup["inline_keyboard"] == nil {
		t.Fatalf("missing keyboard: %#v", bodies[0])
	}
	if bodies[1]["chat_id"] != "12345" || bodies[1]["text"] != "hello" {
		t.Fatalf("notify body = %#v", bodies[1])
	}
	last := bodies[len(bodies)-1]
	if last["chat_id"] != "99" || last["text"] != "webhook.test" {
		t.Fatalf("plain telegram body = %#v", last)
	}
	if _, ok := last["reply_markup"]; ok {
		t.Fatalf("plain telegram should omit keyboard: %#v", last)
	}
}

func TestWebhookExistingJSONAndSignatureUnchanged(t *testing.T) {
	var mu sync.Mutex
	var gotSig, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotSig, gotBody = r.Header.Get("webhook-signature"), string(body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	svc, path := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "legacy", Target: "*", URL: srv.URL + "/hook", Secret: testSecret, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var format, chatID, keyboard string
	if err := db.QueryRow(`SELECT format, telegram_chat_id, telegram_keyboard FROM webhooks WHERE id='legacy'`).Scan(&format, &chatID, &keyboard); err != nil {
		t.Fatal(err)
	}
	if format != "" || chatID != "" || keyboard != "" {
		t.Fatalf("legacy defaults format=%q chat=%q keyboard=%q", format, chatID, keyboard)
	}
	if err := svc.TestWebhook(ctx, "legacy"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotSig == "" || !strings.Contains(gotBody, `"kind":"webhook.test"`) {
		t.Fatalf("legacy delivery sig=%q body=%s", gotSig, gotBody)
	}
}

func TestWebhookTelegramValidation(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "tg", Target: "*", URL: "https://example.com/send", Format: "telegram"}); err == nil || !strings.Contains(err.Error(), "telegram_chat_id") {
		t.Fatalf("missing chat id err = %v", err)
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "tg", Target: "*", URL: "https://example.com/send", Format: "sms", TelegramChatID: "1"}); err == nil || !strings.Contains(err.Error(), "format must") {
		t.Fatalf("bad format err = %v", err)
	}
}

func TestWebhookTelegramRejectsOKFalse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"description":"chat not found"}`))
	}))
	t.Cleanup(srv.Close)
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey, WebhookMaxRetries: 0})
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{
		ID: "tg", Target: "*", URL: srv.URL, Format: "telegram", TelegramChatID: "1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(context.Background(), "tg"); err == nil || !strings.Contains(err.Error(), "telegram send failed") {
		t.Fatalf("ok=false err = %v", err)
	}
}

func TestWebhookTelegramKeyboardAcceptsNonStringFields(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	kb := json.RawMessage(`[[{"text":"Pay","pay":true},{"text":"App","web_app":{"url":"https://example.com"}}]]`)
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{
		ID: "tg", Target: "*", URL: "https://example.com/send", Format: "telegram", TelegramChatID: "1", TelegramKeyboard: kb,
	}); err != nil {
		t.Fatalf("non-string keyboard fields rejected: %v", err)
	}
}

func TestWebhookPlaceholderRemovalRejectsNonSigningSecret(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "ph", Target: "*", URL: "https://example.com/bot{secret}/send", Secret: placeholderToken,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "ph", URL: "https://example.com/hook"}); err == nil || !strings.Contains(err.Error(), "secret:") {
		t.Fatalf("retained placeholder secret accepted for signing url: %v", err)
	}
}

type encodedLeakTransport struct{}

func (encodedLeakTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("Post %q: dial tcp: connection refused", req.URL.String())
}

type timeoutBody struct{}

func (timeoutBody) Read([]byte) (int, error) { return 0, timeoutError{} }
func (timeoutBody) Close() error             { return nil }

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

type telegramTimeoutTransport struct{ hits int }

func (t *telegramTimeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.hits++
	return &http.Response{StatusCode: http.StatusOK, Body: timeoutBody{}, Header: make(http.Header)}, nil
}

func TestWebhookTelegramBodyReadTimeoutIsRetried(t *testing.T) {
	tr := &telegramTimeoutTransport{}
	svc, _ := openNotify(t, notify.Config{
		WebhookKey: testKey, WebhookMaxRetries: 2, WebhookRetryInitialInterval: time.Millisecond,
		HTTPClient: &http.Client{Transport: tr},
	})
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{
		ID: "tg", Target: "*", URL: "https://example.com/send", Format: "telegram", TelegramChatID: "1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(context.Background(), "tg"); err == nil {
		t.Fatal("expected timeout error")
	}
	if tr.hits != 3 {
		t.Fatalf("hits = %d, want 3 (1 + 2 retries)", tr.hits)
	}
}

func TestWebhookUnrelatedUpdateDoesNotDecryptSecret(t *testing.T) {
	svc, path := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "keep", Target: "*", URL: "https://example.com/hook", Secret: testSecret, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE webhooks SET secret_ct = ?, secret_nonce = ? WHERE id = 'keep'`, []byte("bad-ct"), []byte("bad-nonce-12")); err != nil {
		t.Fatal(err)
	}
	info, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "keep", Enabled: false})
	if err != nil || info.Enabled || !info.HasSecret {
		t.Fatalf("disable with unreadable secret = %+v err=%v", info, err)
	}
}

func TestWebhookSecretPlaceholderRedactsEncodedURL(t *testing.T) {
	secret := "tok/en value"
	svc, _ := openNotify(t, notify.Config{
		WebhookKey: testKey, WebhookMaxRetries: 0, HTTPClient: &http.Client{Transport: encodedLeakTransport{}},
	})
	rawURL := "https://example.com/bot{secret}/send"
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{ID: "ph", Target: "*", URL: rawURL, Secret: secret, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	err := svc.TestWebhook(context.Background(), "ph")
	if err == nil {
		t.Fatal("expected network error")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "tok/en") || strings.Contains(err.Error(), "tok%2Fen") {
		t.Fatalf("encoded secret leaked: %v", err)
	}
	if !strings.Contains(err.Error(), "{secret}") {
		t.Fatalf("redacted error missing placeholder: %v", err)
	}
}
