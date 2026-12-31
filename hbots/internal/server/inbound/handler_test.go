package inbound_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/server/inbound"
)

const testSecret = "inbound-test-secret-value"

type fakeSecrets map[string]string

func (f fakeSecrets) Get(_ context.Context, key string) (string, error) {
	v, ok := f[key]
	if !ok {
		return "", errors.New("secret not found")
	}
	return v, nil
}

type fakeGate struct {
	mu      sync.Mutex
	calls   []botgate.ExecuteRequest
	started chan struct{}
	block   chan struct{}
	n       atomic.Int32
}

func (g *fakeGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.n.Add(1)
	g.mu.Lock()
	g.calls = append(g.calls, req)
	g.mu.Unlock()
	if g.started != nil {
		select {
		case <-g.started:
		default:
			close(g.started)
		}
	}
	if g.block != nil {
		<-g.block
	}
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
}

func (g *fakeGate) Query(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	return g.Command(ctx, req)
}

func (g *fakeGate) snapshot() []botgate.ExecuteRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]botgate.ExecuteRequest, len(g.calls))
	copy(out, g.calls)
	return out
}

func testEndpoint() inbound.Endpoint {
	return inbound.Endpoint{
		Name:         "telegram",
		SecretHeader: "X-Telegram-Bot-Api-Secret-Token",
		SecretName:   "telegram_webhook_secret",
		DedupPath:    "update_id",
		Pipeline:     "inbound.telegram",
	}
}

func startHandler(t *testing.T, maxBody int64, gate *fakeGate) (*inbound.Handler, *inbound.Store) {
	t.Helper()
	store, err := inbound.Open(filepath.Join(t.TempDir(), "inbound.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if maxBody <= 0 {
		maxBody = 1 << 20
	}
	h := inbound.NewHandler(store, []inbound.Endpoint{testEndpoint()}, fakeSecrets{"telegram_webhook_secret": testSecret}, gate, maxBody)
	t.Cleanup(h.Close)
	return h, store
}

func postHook(t *testing.T, h http.Handler, secret, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/telegram", strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func waitCalls(t *testing.T, gate *fakeGate, n int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if gate.n.Load() >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pipeline calls = %d, want >= %d", gate.n.Load(), n)
}

func TestRejectsMissingOrWrongSecretWithoutPersist(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 0, gate)
	body := `{"update_id":11,"message":{"text":"hi"}}`

	missing := postHook(t, h, "", body)
	if missing.Code != http.StatusUnauthorized {
		t.Fatalf("missing secret status = %d, want 401", missing.Code)
	}
	wrong := postHook(t, h, "wrong-secret", body)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret status = %d, want 401", wrong.Code)
	}
	if store.Count() != 0 {
		t.Fatalf("rejected requests must not persist, count=%d", store.Count())
	}
	time.Sleep(50 * time.Millisecond)
	if gate.n.Load() != 0 {
		t.Fatalf("rejected requests must not trigger pipeline, calls=%d", gate.n.Load())
	}
}

func TestAcceptsValidSecretPersistsThenReturnsOK(t *testing.T) {
	gate := &fakeGate{started: make(chan struct{}), block: make(chan struct{})}
	h, store := startHandler(t, 0, gate)
	body := `{"update_id":42,"message":{"text":"hello"}}`

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postHook(t, h, testSecret, body) }()

	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return before pipeline finished")
	}
	if store.Count() != 1 {
		t.Fatalf("event must be persisted before 200, count=%d", store.Count())
	}
	st, err := store.Status("telegram", "42")
	if err != nil {
		t.Fatal(err)
	}
	if st != "pending" && st != "processing" && st != "done" {
		t.Fatalf("status = %q", st)
	}
	close(gate.block)
	waitCalls(t, gate, 1)
	calls := gate.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	if calls[0].PipelineName != "inbound.telegram" {
		t.Fatalf("pipeline = %q", calls[0].PipelineName)
	}
	if len(calls[0].Secrets) != 0 {
		t.Fatalf("inbound pipeline must not receive identity secrets: %#v", calls[0].Secrets)
	}
	if calls[0].Inputs["raw"] != body {
		t.Fatalf("raw = %#v", calls[0].Inputs["raw"])
	}
	if calls[0].Inputs["dedup_key"] != "42" {
		t.Fatalf("dedup_key = %#v", calls[0].Inputs["dedup_key"])
	}
}

func TestPipelineBodyKeepsJSONNumber(t *testing.T) {
	gate := &fakeGate{}
	h, _ := startHandler(t, 0, gate)
	body := `{"update_id":9007199254740993}`
	rec := postHook(t, h, testSecret, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	waitCalls(t, gate, 1)
	got, _ := gate.snapshot()[0].Inputs["body"].(map[string]any)["update_id"]
	n, ok := got.(json.Number)
	if !ok || n.String() != "9007199254740993" {
		t.Fatalf("body.update_id = %#v, want json.Number 9007199254740993", got)
	}
}

func TestCloseRejectsNewRequests(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 0, gate)
	h.Close()
	rec := postHook(t, h, testSecret, `{"update_id":1}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed handler status = %d, want 503", rec.Code)
	}
	if store.Count() != 0 || gate.n.Load() != 0 {
		t.Fatal("closed handler must not persist or dispatch")
	}
}

func TestDuplicateDeliveryTriggersPipelineOnce(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 0, gate)
	body := `{"update_id":7}`

	first := postHook(t, h, testSecret, body)
	second := postHook(t, h, testSecret, body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("duplicate status first=%d second=%d", first.Code, second.Code)
	}
	waitCalls(t, gate, 1)
	time.Sleep(80 * time.Millisecond)
	if gate.n.Load() != 1 {
		t.Fatalf("duplicate delivery triggered pipeline %d times", gate.n.Load())
	}
	if store.Count() != 1 {
		t.Fatalf("count=%d", store.Count())
	}
}

func TestConcurrentDuplicateDeliveryTriggersPipelineOnce(t *testing.T) {
	gate := &fakeGate{}
	h, _ := startHandler(t, 0, gate)
	body := `{"update_id":99}`
	var wg sync.WaitGroup
	codes := make([]int, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = postHook(t, h, testSecret, body).Code
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("concurrent request %d status=%d", i, code)
		}
	}
	waitCalls(t, gate, 1)
	time.Sleep(80 * time.Millisecond)
	if gate.n.Load() != 1 {
		t.Fatalf("concurrent duplicates triggered pipeline %d times", gate.n.Load())
	}
}

func TestRejectsOversizedBody(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 32, gate)
	body := `{"update_id":1,"pad":"` + strings.Repeat("x", 64) + `"}`
	rec := postHook(t, h, testSecret, body)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", rec.Code)
	}
	if store.Count() != 0 || gate.n.Load() != 0 {
		t.Fatalf("oversized body must not persist or run pipeline")
	}
}

func TestRejectsMissingDedupKey(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 0, gate)
	rec := postHook(t, h, testSecret, `{"message":{"text":"no id"}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing dedup status = %d, want 400", rec.Code)
	}
	if store.Count() != 0 {
		t.Fatal("missing dedup must not persist")
	}
}

func TestPersistFailureDoesNotReturnOK(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 0, gate)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	rec := postHook(t, h, testSecret, `{"update_id":3}`)
	if rec.Code == http.StatusOK {
		t.Fatal("persist failure must not return 200")
	}
	if rec.Code < 500 {
		t.Fatalf("persist failure status = %d, want 5xx", rec.Code)
	}
	time.Sleep(50 * time.Millisecond)
	if gate.n.Load() != 0 {
		t.Fatal("persist failure must not trigger pipeline")
	}
}

func TestReplayPendingAfterRestart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "inbound.db")
	store, err := inbound.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := store.Insert("telegram", "55", `{"update_id":55}`)
	if err != nil || !inserted {
		t.Fatalf("insert pending: inserted=%v err=%v", inserted, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = inbound.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	gate := &fakeGate{}
	h := inbound.NewHandler(store, []inbound.Endpoint{testEndpoint()}, fakeSecrets{"telegram_webhook_secret": testSecret}, gate, 1<<20)
	t.Cleanup(h.Close)
	h.Replay()
	waitCalls(t, gate, 1)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, err := store.Status("telegram", "55")
		if err == nil && st == "done" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := store.Status("telegram", "55")
	t.Fatalf("replayed event status = %q, want done", st)
}

func TestLogsDoNotContainSecret(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	gate := &fakeGate{}
	h, _ := startHandler(t, 0, gate)
	_ = postHook(t, h, "wrong-"+testSecret, `{"update_id":1}`)
	_ = postHook(t, h, testSecret, `{"update_id":1}`)
	waitCalls(t, gate, 1)
	logged := buf.String()
	if strings.Contains(logged, testSecret) {
		t.Fatalf("log leaked secret: %s", logged)
	}
}

func TestUnknownEndpointIsNotFound(t *testing.T) {
	gate := &fakeGate{}
	h, _ := startHandler(t, 0, gate)
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/missing", strings.NewReader(`{"update_id":1}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", testSecret)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown endpoint status = %d", rec.Code)
	}
}

func TestInvalidJSONRejected(t *testing.T) {
	gate := &fakeGate{}
	h, store := startHandler(t, 0, gate)
	rec := postHook(t, h, testSecret, `{not-json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d", rec.Code)
	}
	if store.Count() != 0 {
		t.Fatal("invalid json must not persist")
	}
}

func TestNestedDedupPath(t *testing.T) {
	gate := &fakeGate{}
	store, err := inbound.Open(filepath.Join(t.TempDir(), "inbound.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ep := testEndpoint()
	ep.DedupPath = "event.id"
	h := inbound.NewHandler(store, []inbound.Endpoint{ep}, fakeSecrets{"telegram_webhook_secret": testSecret}, gate, 1<<20)
	t.Cleanup(h.Close)
	rec := postHook(t, h, testSecret, `{"event":{"id":"abc"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("nested path status = %d body=%s", rec.Code, rec.Body.String())
	}
	waitCalls(t, gate, 1)
	if gate.snapshot()[0].Inputs["dedup_key"] != "abc" {
		t.Fatalf("dedup_key = %#v", gate.snapshot()[0].Inputs["dedup_key"])
	}
}

func TestBearerTokenIsNotRequired(t *testing.T) {
	gate := &fakeGate{}
	h, _ := startHandler(t, 0, gate)
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/telegram", strings.NewReader(`{"update_id":8}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", testSecret)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("no bearer status = %d", rec.Code)
	}
	waitCalls(t, gate, 1)
}
