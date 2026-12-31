package hook_test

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

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/hook"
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

type call struct {
	pipeline string
	inputs   map[string]any
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   []call
	started chan struct{}
	block   chan struct{}
	n       atomic.Int32
}

func (g *fakeRunner) run(_ context.Context, pipeline string, inputs map[string]any) error {
	g.n.Add(1)
	g.mu.Lock()
	g.calls = append(g.calls, call{pipeline: pipeline, inputs: inputs})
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
	return nil
}

func (g *fakeRunner) snapshot() []call {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]call, len(g.calls))
	copy(out, g.calls)
	return out
}

func testEndpoint() hook.Endpoint {
	return hook.Endpoint{
		Name:         "telegram",
		SecretHeader: "X-Telegram-Bot-Api-Secret-Token",
		SecretName:   "telegram_webhook_secret",
		DedupPath:    "update_id",
		Pipeline:     "inbound.telegram",
	}
}

func startService(t *testing.T, maxBody int64, runner *fakeRunner) *hook.Service {
	t.Helper()
	if maxBody <= 0 {
		maxBody = 1 << 20
	}
	svc, err := hook.NewService(hook.Config{
		DBPath:       filepath.Join(t.TempDir(), "inbound.db"),
		MaxBodyBytes: maxBody,
		Endpoints:    []hook.Endpoint{testEndpoint()},
		Secrets:      fakeSecrets{"telegram_webhook_secret": testSecret},
		Runner:       runner.run,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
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

func waitCalls(t *testing.T, runner *fakeRunner, n int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runner.n.Load() >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pipeline calls = %d, want >= %d", runner.n.Load(), n)
}

func TestNewServiceAndNewPlugin(t *testing.T) {
	if err := hook.NewPlugin(nil).Register(&captureRegistrar{}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	p := hook.NewPlugin(svc)
	if p.Name() != "hook" {
		t.Fatalf("Name = %q", p.Name())
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := p.Register(reg); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.steps["hook.status"]; !ok {
		t.Fatal("missing hook.status")
	}
}

func TestRejectsMissingOrWrongSecretWithoutPersist(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	body := `{"update_id":11,"message":{"text":"hi"}}`
	if postHook(t, svc.Handler(), "", body).Code != http.StatusUnauthorized {
		t.Fatal("missing secret must be rejected")
	}
	if postHook(t, svc.Handler(), "wrong-secret", body).Code != http.StatusUnauthorized {
		t.Fatal("wrong secret must be rejected")
	}
	if svc.Count() != 0 || runner.n.Load() != 0 {
		t.Fatal("rejected requests must not persist or trigger pipeline")
	}
}

func TestAcceptsValidSecretPersistsThenReturnsOK(t *testing.T) {
	runner := &fakeRunner{started: make(chan struct{}), block: make(chan struct{})}
	svc := startService(t, 0, runner)
	body := `{"update_id":42,"message":{"text":"hello"}}`
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postHook(t, svc.Handler(), testSecret, body) }()
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return before pipeline finished")
	}
	if svc.Count() != 1 {
		t.Fatalf("event must be persisted before 200, count=%d", svc.Count())
	}
	close(runner.block)
	waitCalls(t, runner, 1)
	got := runner.snapshot()[0]
	if got.pipeline != "inbound.telegram" || got.inputs["raw"] != body || got.inputs["dedup_key"] != "42" {
		t.Fatalf("call = %#v", got)
	}
}

func TestPipelineBodyKeepsJSONNumber(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	if postHook(t, svc.Handler(), testSecret, `{"update_id":9007199254740993}`).Code != http.StatusOK {
		t.Fatal("expected 200")
	}
	waitCalls(t, runner, 1)
	got, _ := runner.snapshot()[0].inputs["body"].(map[string]any)["update_id"]
	n, ok := got.(json.Number)
	if !ok || n.String() != "9007199254740993" {
		t.Fatalf("body.update_id = %#v", got)
	}
}

func TestCloseRejectsNewRequests(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	if postHook(t, svc.Handler(), testSecret, `{"update_id":1}`).Code != http.StatusServiceUnavailable {
		t.Fatal("closed handler must reject new requests")
	}
	if svc.Count() != 0 || runner.n.Load() != 0 {
		t.Fatal("closed handler must not persist or dispatch")
	}
}

func TestDuplicateDeliveryTriggersPipelineOnce(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	body := `{"update_id":7}`
	first := postHook(t, svc.Handler(), testSecret, body)
	second := postHook(t, svc.Handler(), testSecret, body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("duplicate status first=%d second=%d", first.Code, second.Code)
	}
	waitCalls(t, runner, 1)
	time.Sleep(80 * time.Millisecond)
	if runner.n.Load() != 1 || svc.Count() != 1 {
		t.Fatalf("duplicate triggered %d times count=%d", runner.n.Load(), svc.Count())
	}
}

func TestConcurrentDuplicateDeliveryTriggersPipelineOnce(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	var wg sync.WaitGroup
	codes := make([]int, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = postHook(t, svc.Handler(), testSecret, `{"update_id":99}`).Code
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("concurrent request %d status=%d", i, code)
		}
	}
	waitCalls(t, runner, 1)
	time.Sleep(80 * time.Millisecond)
	if runner.n.Load() != 1 {
		t.Fatalf("concurrent duplicates triggered pipeline %d times", runner.n.Load())
	}
}

func TestRejectsOversizedBody(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 32, runner)
	rec := postHook(t, svc.Handler(), testSecret, `{"update_id":1,"pad":"`+strings.Repeat("x", 64)+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge || svc.Count() != 0 || runner.n.Load() != 0 {
		t.Fatalf("oversized status=%d count=%d calls=%d", rec.Code, svc.Count(), runner.n.Load())
	}
}

func TestRejectsMissingDedupKey(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	if postHook(t, svc.Handler(), testSecret, `{"message":{"text":"no id"}}`).Code != http.StatusBadRequest || svc.Count() != 0 {
		t.Fatal("missing dedup key must be rejected")
	}
}

func TestReplayPendingAfterRestart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "inbound.db")
	svc, err := hook.NewService(hook.Config{
		DBPath: dbPath, Endpoints: []hook.Endpoint{testEndpoint()},
		Secrets: fakeSecrets{"telegram_webhook_secret": testSecret},
		Runner:  (&fakeRunner{}).run,
	})
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := svc.Insert("telegram", "55", `{"update_id":55}`)
	if err != nil || !inserted {
		t.Fatalf("insert pending: inserted=%v err=%v", inserted, err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	svc, err = hook.NewService(hook.Config{
		DBPath: dbPath, Endpoints: []hook.Endpoint{testEndpoint()},
		Secrets: fakeSecrets{"telegram_webhook_secret": testSecret},
		Runner:  runner.run,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	svc.Replay()
	waitCalls(t, runner, 1)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, err := svc.EventStatus("telegram", "55")
		if err == nil && st == "done" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := svc.EventStatus("telegram", "55")
	t.Fatalf("replayed event status = %q, want done", st)
}

func TestLogsDoNotContainSecret(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	_ = postHook(t, svc.Handler(), "wrong-"+testSecret, `{"update_id":1}`)
	_ = postHook(t, svc.Handler(), testSecret, `{"update_id":1}`)
	waitCalls(t, runner, 1)
	if strings.Contains(buf.String(), testSecret) {
		t.Fatalf("log leaked secret: %s", buf.String())
	}
}

func TestUnknownEndpointIsNotFound(t *testing.T) {
	svc := startService(t, 0, &fakeRunner{})
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/missing", strings.NewReader(`{"update_id":1}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", testSecret)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown endpoint status = %d", rec.Code)
	}
}

func TestInvalidJSONRejected(t *testing.T) {
	svc := startService(t, 0, &fakeRunner{})
	if postHook(t, svc.Handler(), testSecret, `{not-json`).Code != http.StatusBadRequest || svc.Count() != 0 {
		t.Fatal("invalid json must be rejected")
	}
}

func TestNestedDedupPath(t *testing.T) {
	runner := &fakeRunner{}
	ep := testEndpoint()
	ep.DedupPath = "event.id"
	svc, err := hook.NewService(hook.Config{
		DBPath: filepath.Join(t.TempDir(), "inbound.db"), Endpoints: []hook.Endpoint{ep},
		Secrets: fakeSecrets{"telegram_webhook_secret": testSecret}, Runner: runner.run,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if postHook(t, svc.Handler(), testSecret, `{"event":{"id":"abc"}}`).Code != http.StatusOK {
		t.Fatal("nested path should be accepted")
	}
	waitCalls(t, runner, 1)
	if runner.snapshot()[0].inputs["dedup_key"] != "abc" {
		t.Fatalf("dedup_key = %#v", runner.snapshot()[0].inputs["dedup_key"])
	}
}

func TestBearerTokenIsNotRequired(t *testing.T) {
	runner := &fakeRunner{}
	svc := startService(t, 0, runner)
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/telegram", strings.NewReader(`{"update_id":8}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", testSecret)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("no bearer status = %d", rec.Code)
	}
	waitCalls(t, runner, 1)
}

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
}

func (r *captureRegistrar) Host() contract.Host { return nil }
func (r *captureRegistrar) RegisterStep(step contract.StepExecutor) {
	if r.steps == nil {
		r.steps = map[string]contract.StepExecutor{}
	}
	r.steps[step.Type()] = step
}
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)    {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider) {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {
}
