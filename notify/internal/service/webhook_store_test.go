package service_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	notify "github.com/SongZihuan/hbots/notify/internal/service"
)

var (
	testKey    = bytes.Repeat([]byte{7}, 32)
	testSecret = "whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
)

type recorder struct {
	mu   sync.Mutex
	hits map[string]int
	srv  *httptest.Server
}

func newRecorder(t *testing.T, status int) *recorder {
	r := &recorder{hits: map[string]int{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.hits[req.URL.Path]++
		r.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *recorder) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hits[path]
}

func runSvc(t *testing.T, svc *notify.Service) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = svc.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not met in time")
}

func upsert(t *testing.T, svc *notify.Service, id, target, url string, enabled bool) {
	t.Helper()
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{ID: id, Target: target, URL: url, Enabled: enabled}); err != nil {
		t.Fatalf("Upsert %s: %v", id, err)
	}
}

func TestWebhookValidation(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	for _, target := range []string{"*", "user:a", "role:admin"} {
		if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "ok", Target: target, URL: "https://example.com/h"}); err != nil {
			t.Errorf("target %q rejected: %v", target, err)
		}
	}
	for _, target := range []string{"", "user:", "role: ", "alice", "admin", "**"} {
		if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "x", Target: target, URL: "https://example.com"}); err == nil {
			t.Errorf("target %q accepted", target)
		}
	}
	for _, u := range []string{"", "ftp://a.com", "http://", "example.com", "://bad", "/path"} {
		if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "x", Target: "*", URL: u}); err == nil {
			t.Errorf("url %q accepted", u)
		}
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "x", Target: "*", URL: "http://a.com", Secret: "not-valid"}); err == nil {
		t.Error("invalid secret accepted")
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{Target: "*", URL: "http://a.com"}); err == nil {
		t.Error("empty id accepted")
	}
}

func TestWebhookSecretEncryptedAtRest(t *testing.T) {
	svc, path := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "a", Target: "*", URL: "http://a.com", Secret: testSecret, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var ct, nonce []byte
	if err := db.QueryRow(`SELECT secret_ct, secret_nonce FROM webhooks WHERE id='a'`).Scan(&ct, &nonce); err != nil {
		t.Fatal(err)
	}
	if len(ct) == 0 || len(nonce) == 0 || bytes.Contains(ct, []byte(testSecret)) || bytes.Contains(ct, []byte("0123456789abcdef")) {
		t.Fatalf("secret not encrypted: ct=%x nonce=%x", ct, nonce)
	}
}

func TestWebhookSecretRequiresKey(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	_, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "a", Target: "*", URL: "http://a.com", Secret: testSecret})
	if !errors.Is(err, notify.ErrWebhookKeyRequired) {
		t.Fatalf("err = %v, want ErrWebhookKeyRequired", err)
	}
	if list, _ := svc.ListWebhooks(ctx); len(list) != 0 {
		t.Fatalf("webhook saved despite error: %v", list)
	}
	upsert(t, svc, "plain", "*", "http://a.com", true)
	if _, err := notify.Open(notify.Config{DBPath: t.TempDir() + "/x.db", WebhookKey: []byte("short")}); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestWebhookListGetRedactedAndSecretSemantics(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "a", Target: "user:x", URL: "http://a.com", Secret: testSecret, Headers: map[string]string{"X-A": "1"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	upsert(t, svc, "b", "*", "http://b.com", false)
	list, err := svc.ListWebhooks(ctx)
	if err != nil || len(list) != 2 || !list[0].HasSecret || list[1].HasSecret || !list[0].Enabled || list[1].Enabled {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if got := strings.Join(list[0].HeaderNames, ","); got != "X-A" {
		t.Fatalf("header names = %q", got)
	}
	// update without secret keeps it
	info, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "a", Target: "role:admin", URL: "http://a2.com", Enabled: true})
	if err != nil || !info.HasSecret || info.Target != "role:admin" {
		t.Fatalf("update = %+v err=%v", info, err)
	}
	got, err := svc.GetWebhook(ctx, "a")
	if err != nil || !got.HasSecret || !got.CreatedAt.Equal(list[0].CreatedAt) {
		t.Fatalf("get = %+v err=%v", got, err)
	}
	info, _ = svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "a", Target: "*", URL: "http://a.com", ClearSecret: true})
	if info.HasSecret {
		t.Fatal("secret not cleared")
	}
	if _, err := svc.GetWebhook(ctx, "nope"); !errors.Is(err, notify.ErrWebhookNotFound) {
		t.Fatalf("get missing err = %v", err)
	}
	if err := svc.DeleteWebhook(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteWebhook(ctx, "a"); !errors.Is(err, notify.ErrWebhookNotFound) {
		t.Fatalf("delete missing err = %v", err)
	}
}

func TestWebhookExactRoutingAndDedup(t *testing.T) {
	rec := newRecorder(t, 200)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey:   testKey,
		RoleResolver: func(context.Context, string) ([]string, error) { return []string{"u1", "u2", "u3"}, nil },
	})
	upsert(t, svc, "ux", "user:x", rec.srv.URL+"/ux", true)
	upsert(t, svc, "uy", "user:y", rec.srv.URL+"/uy", true)
	upsert(t, svc, "rb", "role:bot", rec.srv.URL+"/rb", true)
	upsert(t, svc, "ra", "role:admin", rec.srv.URL+"/ra", true)
	upsert(t, svc, "all", "*", rec.srv.URL+"/all", true)
	upsert(t, svc, "off", "*", rec.srv.URL+"/off", false)
	runSvc(t, svc)
	ctx := context.Background()
	if err := svc.Notify(ctx, "user:x", "k", nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.Notify(ctx, "role:bot", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return rec.count("/ux") == 1 && rec.count("/rb") == 1 && rec.count("/all") == 2 })
	time.Sleep(50 * time.Millisecond)
	for path, want := range map[string]int{"/ux": 1, "/uy": 0, "/rb": 1, "/ra": 0, "/all": 2, "/off": 0} {
		if got := rec.count(path); got != want {
			t.Errorf("%s hits = %d, want %d", path, got, want)
		}
	}
}

func TestStaticWebhooksCoexistWithDynamic(t *testing.T) {
	rec := newRecorder(t, 200)
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey, Webhooks: []notify.WebhookConfig{{URL: rec.srv.URL + "/static"}}})
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "user:x", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return rec.count("/static") == 1 })
	upsert(t, svc, "dyn", "user:x", rec.srv.URL+"/dyn", true) // effective without restart
	if err := svc.Notify(context.Background(), "user:x", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return rec.count("/static") == 2 && rec.count("/dyn") == 1 })
}

func TestWebhookFailureKeepsInboxAndSendSucceeds(t *testing.T) {
	rec := newRecorder(t, 500)
	var failures atomic.Int32
	svc, _ := openNotify(t, notify.Config{
		WebhookKey: testKey, WebhookMaxRetries: 2, WebhookRetryInitialInterval: time.Millisecond,
		OnWebhookError: func(notify.WebhookFailure) { failures.Add(1) },
	})
	upsert(t, svc, "a", "*", rec.srv.URL+"/a", true)
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "user:x", "k", nil); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	waitFor(t, func() bool { return failures.Load() == 1 })
	if got := rec.count("/a"); got != 3 {
		t.Errorf("hits = %d, want 3 (1 + 2 retries)", got)
	}
	if items, err := svc.List(context.Background(), notify.ListQuery{UserID: "x"}); err != nil || len(items) != 1 {
		t.Fatalf("inbox = %v err=%v", items, err)
	}
}

func TestWebhookNoRetryOnClientErrorAndTestWebhook(t *testing.T) {
	rec := newRecorder(t, 400)
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey, WebhookRetryInitialInterval: time.Millisecond})
	upsert(t, svc, "a", "*", rec.srv.URL+"/a", true)
	if err := svc.TestWebhook(context.Background(), "a"); err == nil {
		t.Fatal("expected error for 400")
	}
	if got := rec.count("/a"); got != 1 {
		t.Errorf("hits = %d, want 1", got)
	}
	ok := newRecorder(t, 200)
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{ID: "s", Target: "*", URL: ok.srv.URL + "/s", Secret: testSecret}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(context.Background(), "s"); err != nil || ok.count("/s") != 1 {
		t.Fatalf("test err=%v hits=%d", err, ok.count("/s"))
	}
	if err := svc.TestWebhook(context.Background(), "missing"); !errors.Is(err, notify.ErrWebhookNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestWebhookTestHonorsContextCancel(t *testing.T) {
	rec := newRecorder(t, 500)
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey, WebhookMaxRetries: 10, WebhookRetryInitialInterval: time.Second})
	upsert(t, svc, "a", "*", rec.srv.URL+"/a", true)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := svc.TestWebhook(ctx, "a"); err == nil || time.Since(start) > time.Second {
		t.Fatalf("err=%v elapsed=%s", err, time.Since(start))
	}
}

func TestWebhookRoutingNormalizesDestinationAliases(t *testing.T) {
	rec := newRecorder(t, 200)
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	upsert(t, svc, "u", "user:alice", rec.srv.URL+"/u", true)
	upsert(t, svc, "r", "role:admin", rec.srv.URL+"/r", true)
	runSvc(t, svc)
	ctx := context.Background()
	for _, to := range []string{"alice", "user: alice", "role: admin"} {
		if err := svc.Notify(ctx, to, "k", nil); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return rec.count("/u") == 2 && rec.count("/r") == 1 })
}

func TestWebhookLookupErrorsAreNotNotFound(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.GetWebhook(ctx, "x"); err == nil || errors.Is(err, notify.ErrWebhookNotFound) {
		t.Fatalf("canceled GetWebhook err = %v", err)
	}
	if err := svc.TestWebhook(ctx, "x"); err == nil || errors.Is(err, notify.ErrWebhookNotFound) {
		t.Fatalf("canceled TestWebhook err = %v", err)
	}
	if _, err := svc.GetWebhook(context.Background(), "missing"); !errors.Is(err, notify.ErrWebhookNotFound) {
		t.Fatalf("missing id err = %v", err)
	}
}

func TestWebhookUpdatePreservesOrClearsHeaders(t *testing.T) {
	var mu sync.Mutex
	var lastAuth, lastEnv string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth, lastEnv = r.Header.Get("X-Auth"), r.Header.Get("X-Env")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey, WebhookRetryInitialInterval: time.Millisecond})
	ctx := context.Background()
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "h1", Target: "user:alice", URL: srv.URL,
		Headers: map[string]string{"X-Auth": "secret-val", "X-Env": "prod"}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "h1", Target: "user:alice", URL: srv.URL, Headers: nil, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(info.HeaderNames, ","); got != "X-Auth,X-Env" {
		t.Fatalf("preserved HeaderNames = %q, want X-Auth,X-Env", got)
	}
	if err := svc.TestWebhook(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotAuth, gotEnv := lastAuth, lastEnv
	mu.Unlock()
	if gotAuth != "secret-val" || gotEnv != "prod" {
		t.Fatalf("delivered headers = (%q, %q), want (secret-val, prod)", gotAuth, gotEnv)
	}

	cleared, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "h1", Target: "user:alice", URL: srv.URL, Headers: map[string]string{}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared.HeaderNames) != 0 {
		t.Fatalf("cleared HeaderNames = %v, want empty", cleared.HeaderNames)
	}
	if err := svc.TestWebhook(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotAuth, gotEnv = lastAuth, lastEnv
	mu.Unlock()
	if gotAuth != "" || gotEnv != "" {
		t.Fatalf("headers after clear = (%q, %q), want empty", gotAuth, gotEnv)
	}
}

func TestWebhookTransactionalPartialUpdateAndUpdateOnly(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()

	// UpdateOnly on missing webhook (both full and partial payloads) returns ErrWebhookNotFound and creates nothing.
	for _, in := range []notify.WebhookInput{
		{ID: "missing-full", Target: "user:a", URL: "https://example.com/a", UpdateOnly: true},
		{ID: "missing-partial", KeepEnabled: true, UpdateOnly: true},
	} {
		if _, created, err := svc.SaveWebhook(ctx, in); !errors.Is(err, notify.ErrWebhookNotFound) || created {
			t.Fatalf("UpdateOnly(%s) = created=%t err=%v, want ErrWebhookNotFound", in.ID, created, err)
		}
	}
	if list, err := svc.ListWebhooks(ctx); err != nil || len(list) != 0 {
		t.Fatalf("webhooks after UpdateOnly misses = %+v err=%v", list, err)
	}

	// KeepEnabled on create defaults enabled to true and reports created=true.
	info, created, err := svc.SaveWebhook(ctx, notify.WebhookInput{
		ID: "w1", Target: "user:a", URL: "https://example.com/v1", Secret: testSecret,
		Headers: map[string]string{"X-A": "1"}, KeepEnabled: true,
	})
	if err != nil || !created || !info.Enabled || !info.HasSecret || strings.Join(info.HeaderNames, ",") != "X-A" {
		t.Fatalf("create = %+v created=%t err=%v", info, created, err)
	}

	// Partial UpdateOnly omitting Target/URL/Secret/Headers/Enabled keeps all stored values.
	got, created, err := svc.SaveWebhook(ctx, notify.WebhookInput{ID: "w1", KeepEnabled: true, UpdateOnly: true})
	if err != nil || created || got.Target != "user:a" || got.URL != "https://example.com/v1" || !got.Enabled || !got.HasSecret || strings.Join(got.HeaderNames, ",") != "X-A" {
		t.Fatalf("partial keep = %+v created=%t err=%v", got, created, err)
	}

	// Disable explicitly, then partially update URL -> stays disabled.
	got, created, err = svc.SaveWebhook(ctx, notify.WebhookInput{ID: "w1", Enabled: false, UpdateOnly: true})
	if err != nil || created || got.Enabled || got.URL != "https://example.com/v1" {
		t.Fatalf("disable = %+v created=%t err=%v", got, created, err)
	}
	got, created, err = svc.SaveWebhook(ctx, notify.WebhookInput{ID: "w1", URL: "https://example.com/v2", KeepEnabled: true, UpdateOnly: true})
	if err != nil || created || got.Enabled || got.URL != "https://example.com/v2" || got.Target != "user:a" || !got.HasSecret || strings.Join(got.HeaderNames, ",") != "X-A" {
		t.Fatalf("update url keep disabled = %+v created=%t err=%v", got, created, err)
	}
}

func TestWebhookConcurrentPartialUpdatesDoNotLoseFields(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	ctx := context.Background()

	for i := range 20 {
		id := "c" + string(rune('a'+i))
		if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
			ID: id, Target: "user:orig", URL: "https://example.com/orig",
			Headers: map[string]string{"X-Keep": "1"}, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		errs := make(chan error, 3)
		updates := []notify.WebhookInput{
			{ID: id, Target: "role:new", KeepEnabled: true, UpdateOnly: true},
			{ID: id, URL: "https://example.com/new", KeepEnabled: true, UpdateOnly: true},
			{ID: id, Enabled: false, UpdateOnly: true},
		}
		var wg sync.WaitGroup
		for _, in := range updates {
			wg.Add(1)
			go func(in notify.WebhookInput) {
				defer wg.Done()
				<-start
				_, _, err := svc.SaveWebhook(ctx, in)
				errs <- err
			}(in)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d concurrent SaveWebhook err: %v", i, err)
			}
		}
		got, err := svc.GetWebhook(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Target != "role:new" || got.URL != "https://example.com/new" || got.Enabled || strings.Join(got.HeaderNames, ",") != "X-Keep" {
			t.Fatalf("round %d lost concurrent update: %+v", i, got)
		}
	}
}
