package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

const testDeliverySecret = "test-notify-hmac-key"

func TestDeliverWebhookSignsRedactsAndRecordsResult(t *testing.T) {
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
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0).UTC()
	svc := notify.New(notify.Config{
		SigningSecret: testDeliverySecret,
		Now:           func() time.Time { return now },
	})
	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:            srv.URL,
		Adapter:        "webhook",
		IdempotencyKey: "deliv-1",
		Message: notify.Message{
			To:   "sales-bot",
			Kind: "run_completed",
			Payload: map[string]any{
				"reason": "notice_delivered",
				"token":  "tok_live_example",
			},
		},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if res.StatusCode != http.StatusAccepted || !res.Delivered || res.Attempts != 1 || !res.Signed {
		t.Fatalf("unexpected result: %#v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(string(gotBody), "tok_live_example") {
		t.Fatalf("outbound body leaked token: %s", gotBody)
	}
	if !notify.VerifyRequest(testDeliverySecret, gotBody, gotHdr.Get(notify.TimestampHeader), gotHdr.Get(notify.SignatureHeader), now, notify.DefaultMaxSkew) {
		t.Fatalf("receiver could not verify signed request")
	}
	var envelope map[string]any
	if err := json.Unmarshal(gotBody, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["to"] != "sales-bot" || envelope["kind"] != "run_completed" {
		t.Fatalf("unexpected envelope: %#v", envelope)
	}

	recorded, ok := svc.Result("deliv-1")
	if !ok || recorded.StatusCode != http.StatusAccepted || !recorded.Delivered {
		t.Fatalf("result not recorded: ok=%v %#v", ok, recorded)
	}
}

func TestDeliverRetriesTransientFailuresThenSucceeds(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
		Sleep:          func(context.Context, time.Duration) error { return nil },
	})
	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     srv.URL,
		Message: notify.Message{To: "sales-bot", Kind: "wakeup"},
	})
	if err != nil {
		t.Fatalf("Deliver after retries: %v", err)
	}
	if attempts.Load() != 3 || res.Attempts != 3 || !res.Delivered {
		t.Fatalf("expected 3 attempts, got attempts=%d result=%#v", attempts.Load(), res)
	}
}

func TestDeliverStopsAfterRetryLimitAndDoesNotRetryClientErrors(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		Sleep:          func(context.Context, time.Duration) error { return nil },
	})
	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     srv.URL,
		Message: notify.Message{To: "sales-bot"},
	})
	if err == nil {
		t.Fatal("expected failure after retry limit")
	}
	if attempts.Load() != 3 || res.Attempts != 3 || res.Delivered {
		t.Fatalf("unexpected retry exhaustion: attempts=%d result=%#v err=%v", attempts.Load(), res, err)
	}

	attempts.Store(0)
	clientErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer clientErr.Close()
	res, err = svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     clientErr.URL,
		Message: notify.Message{To: "sales-bot"},
	})
	if err == nil {
		t.Fatal("expected client error")
	}
	if attempts.Load() != 1 || res.Attempts != 1 {
		t.Fatalf("client errors must not retry, attempts=%d result=%#v", attempts.Load(), res)
	}
}

func TestDeliverHonorsTimeoutAndIdempotentReplay(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{Timeout: 20 * time.Millisecond, MaxAttempts: 1})
	_, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     srv.URL,
		Message: notify.Message{To: "sales-bot"},
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("server was not reached before timeout")
	}

	var hits atomic.Int32
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer okSrv.Close()

	replay := notify.New(notify.Config{SigningSecret: testDeliverySecret})
	req := notify.DeliveryRequest{
		URL:            okSrv.URL,
		IdempotencyKey: "same-key",
		Message:        notify.Message{To: "bot-1", Kind: "wakeup"},
	}
	first, err := replay.Deliver(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := replay.Deliver(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("idempotent replay posted %d times", hits.Load())
	}
	if first.StatusCode != second.StatusCode || !second.Delivered {
		t.Fatalf("replay result mismatch: first=%#v second=%#v", first, second)
	}
}

func TestRegisterAdapterAndRejectUnknownOrEmptyURL(t *testing.T) {
	svc := notify.New(notify.Config{})
	if err := svc.RegisterAdapter(stubAdapter{}); err != nil {
		t.Fatal(err)
	}

	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     srv.URL,
		Adapter: "stub",
		Message: notify.Message{To: "ops", Kind: "approval", Payload: map[string]any{"work_id": "w-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Adapter != "stub" || string(gotBody) != `{"stub":true}` {
		t.Fatalf("custom adapter not used: result=%#v body=%s", res, gotBody)
	}

	if _, err := svc.Deliver(context.Background(), notify.DeliveryRequest{Message: notify.Message{To: "ops"}}); err == nil {
		t.Fatal("expected empty URL error")
	}
	if _, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     srv.URL,
		Adapter: "unknown-im",
		Message: notify.Message{To: "ops"},
	}); err == nil {
		t.Fatal("expected unknown adapter error")
	}
}

func TestDeliverUsesCustomChannelAndSkipsHTTP(t *testing.T) {
	ch := &stubChannel{status: http.StatusOK, body: []byte(`{"via":"channel"}`)}
	svc := notify.New(notify.Config{Channel: ch, SigningSecret: testDeliverySecret})
	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     "https://example.test/hooks/bot",
		Message: notify.Message{To: "bot-1", Kind: "wakeup"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ch.calls != 1 || res.StatusCode != http.StatusOK || string(res.Body) != `{"via":"channel"}` {
		t.Fatalf("custom channel not used: calls=%d result=%#v", ch.calls, res)
	}
	if ch.header.Get(notify.SignatureHeader) == "" || ch.header.Get(notify.TimestampHeader) == "" {
		t.Fatalf("custom channel missing signature headers: %#v", ch.header)
	}
}

func TestDeliverRetriesAfterPerAttemptTimeout(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			time.Sleep(80 * time.Millisecond)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{
		Timeout:     20 * time.Millisecond,
		MaxAttempts: 2,
		Sleep:       func(context.Context, time.Duration) error { return nil },
	})
	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     srv.URL,
		Message: notify.Message{To: "sales-bot"},
	})
	if err != nil {
		t.Fatalf("expected retry after attempt timeout: %v", err)
	}
	if attempts.Load() != 2 || res.Attempts != 2 || !res.Delivered {
		t.Fatalf("shared timeout blocked retry: attempts=%d result=%#v", attempts.Load(), res)
	}
}

func TestDeliverReturnsContextCancellation(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	_, err := notify.New(notify.Config{MaxAttempts: 3}).Deliver(ctx, notify.DeliveryRequest{
		URL:     srv.URL,
		Message: notify.Message{To: "sales-bot"},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestIdempotentWaitHonorsCallerCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{Timeout: time.Second})
	req := notify.DeliveryRequest{
		URL:            srv.URL,
		IdempotencyKey: "inflight",
		Message:        notify.Message{To: "bot-1"},
	}
	done := make(chan error, 1)
	go func() {
		_, err := svc.Deliver(context.Background(), req)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first delivery did not start")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.Deliver(ctx, req)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter ignored cancellation: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("in-flight delivery failed: %v", err)
	}
}

func TestCustomHTTPClientDoesNotFollowRedirects(t *testing.T) {
	finalHits := atomic.Int32{}
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		finalHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer final.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL, http.StatusFound)
	}))
	defer redir.Close()

	client := &http.Client{}
	svc := notify.New(notify.Config{HTTPClient: client, MaxAttempts: 1})
	res, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL:     redir.URL,
		Message: notify.Message{To: "sales-bot"},
	})
	if err == nil || res.Delivered || res.StatusCode != http.StatusFound {
		t.Fatalf("redirect followed or treated as success: result=%#v err=%v", res, err)
	}
	if finalHits.Load() != 0 {
		t.Fatalf("signature headers followed redirect to another host")
	}
	if client.CheckRedirect != nil {
		t.Fatal("caller HTTPClient was mutated")
	}
}

func TestCoalescedWaiterKeepsResultAfterCacheEviction(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{MaxRecords: 1, Timeout: time.Second})
	req := notify.DeliveryRequest{URL: srv.URL, IdempotencyKey: "same", Message: notify.Message{To: "bot-1"}}
	firstDone := make(chan notify.DeliveryResult, 1)
	go func() {
		res, err := svc.Deliver(context.Background(), req)
		if err != nil {
			t.Errorf("first delivery: %v", err)
		}
		firstDone <- res
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first delivery did not start")
	}

	waiterDone := make(chan notify.DeliveryResult, 1)
	go func() {
		res, err := svc.Deliver(context.Background(), req)
		if err != nil {
			t.Errorf("waiter delivery: %v", err)
		}
		waiterDone <- res
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)

	first := <-firstDone
	if _, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL: srv.URL, IdempotencyKey: "other", Message: notify.Message{To: "bot-1"},
	}); err != nil {
		t.Fatal(err)
	}
	waiter := <-waiterDone
	if !first.Delivered || !waiter.Delivered || hits.Load() != 2 {
		t.Fatalf("coalesced waiter redelivered after eviction: hits=%d first=%#v waiter=%#v", hits.Load(), first, waiter)
	}
}

func TestDeliveryRecordsEvictOldestWhenCapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{MaxRecords: 2})
	for _, key := range []string{"k1", "k2", "k3"} {
		if _, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
			URL:            srv.URL,
			IdempotencyKey: key,
			Message:        notify.Message{To: "bot-1"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := svc.Result("k1"); ok {
		t.Fatal("oldest delivery record was not evicted")
	}
	if _, ok := svc.Result("k2"); !ok {
		t.Fatal("k2 should remain")
	}
	if _, ok := svc.Result("k3"); !ok {
		t.Fatal("k3 should remain")
	}
}

type stubAdapter struct{}

func (stubAdapter) Name() string { return "stub" }
func (stubAdapter) BuildBody(map[string]any) ([]byte, string, error) {
	return []byte(`{"stub":true}`), "application/json", nil
}

func TestDeliverDefaultsEmptyAdapterContentType(t *testing.T) {
	var gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := notify.New(notify.Config{})
	if err := svc.RegisterAdapter(emptyTypeAdapter{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Deliver(context.Background(), notify.DeliveryRequest{
		URL: srv.URL, Adapter: "empty-type", Message: notify.Message{To: "ops"},
	}); err != nil {
		t.Fatal(err)
	}
	if gotType != "application/json" {
		t.Fatalf("empty adapter content type = %q", gotType)
	}
}

type emptyTypeAdapter struct{}

func (emptyTypeAdapter) Name() string { return "empty-type" }
func (emptyTypeAdapter) BuildBody(map[string]any) ([]byte, string, error) {
	return []byte(`{"ok":true}`), "", nil
}

type stubChannel struct {
	status int
	body   []byte
	calls  int
	header http.Header
}

func (c *stubChannel) Post(_ context.Context, _ string, header http.Header, _ []byte) (int, []byte, error) {
	c.calls++
	c.header = header.Clone()
	return c.status, c.body, nil
}
