package service_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func TestRoleFanOutDeliversMemberUserWebhooksOnce(t *testing.T) {
	rec := newRecorder(t, 200)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey: testKey,
		RoleResolver: func(context.Context, string) ([]string, error) {
			return []string{"u1", "u2", "u1"}, nil
		},
	})
	upsert(t, svc, "u1a", "user:u1", rec.srv.URL+"/u1a", true)
	upsert(t, svc, "u1b", "user:u1", rec.srv.URL+"/u1b", true)
	upsert(t, svc, "u2", "user:u2", rec.srv.URL+"/u2", true)
	upsert(t, svc, "u3", "user:u3", rec.srv.URL+"/u3", true)
	upsert(t, svc, "rb", "role:bot", rec.srv.URL+"/rb", true)
	upsert(t, svc, "all", "*", rec.srv.URL+"/all", true)
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "role:bot", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return rec.count("/u1a") == 1 && rec.count("/u1b") == 1 && rec.count("/u2") == 1 && rec.count("/rb") == 1 && rec.count("/all") == 1
	})
	time.Sleep(50 * time.Millisecond)
	for path, want := range map[string]int{"/u1a": 1, "/u1b": 1, "/u2": 1, "/u3": 0, "/rb": 1, "/all": 1} {
		if got := rec.count(path); got != want {
			t.Errorf("%s hits = %d, want %d", path, got, want)
		}
	}
}

func TestRoleFanOutMemberWebhookKeepsTelegramFormat(t *testing.T) {
	var mu sync.Mutex
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey:   testKey,
		RoleResolver: func(context.Context, string) ([]string, error) { return []string{"u1"}, nil },
	})
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{
		ID: "u1tg", Target: "user:u1", URL: srv.URL, Format: "telegram", TelegramChatID: "42", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "role:admin", "approval", map[string]any{"text": "please review"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got != nil
	})
	mu.Lock()
	defer mu.Unlock()
	if got["chat_id"] != "42" || got["text"] != "please review" {
		t.Fatalf("member telegram body = %#v", got)
	}
	if _, ok := got["kind"]; ok {
		t.Fatalf("member telegram webhook used default JSON body: %#v", got)
	}
}

func TestRoleFanOutUserWebhookWithoutRoleWebhook(t *testing.T) {
	rec := newRecorder(t, 200)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey:   testKey,
		RoleResolver: func(context.Context, string) ([]string, error) { return []string{"u1"}, nil },
	})
	upsert(t, svc, "u1", "user:u1", rec.srv.URL+"/u1", true)
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "role:admin", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return rec.count("/u1") == 1 })
}

func TestEmptyRoleMembersStillDeliversRoleWebhook(t *testing.T) {
	var mu sync.Mutex
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ids = append(ids, r.Header.Get("webhook-id"))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey:   testKey,
		RoleResolver: func(context.Context, string) ([]string, error) { return nil, nil },
	})
	if _, err := svc.UpsertWebhook(context.Background(), notify.WebhookInput{ID: "ra", Target: "role:admin", URL: srv.URL, Secret: testSecret, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "role:admin", "k", nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.Notify(context.Background(), "role:admin", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(ids) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if ids[0] == "" || ids[0] == "0" || ids[1] == "" || ids[1] == "0" || ids[0] == ids[1] {
		t.Fatalf("empty-role webhook ids = %v, want two distinct non-zero ids", ids)
	}
}

func TestStaticRoleWebhookOmitsMemberUserID(t *testing.T) {
	var mu sync.Mutex
	var got notify.Item
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		var item notify.Item
		_ = json.NewDecoder(r.Body).Decode(&item)
		mu.Lock()
		got = item
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey:   testKey,
		Webhooks:     []notify.WebhookConfig{{URL: srv.URL}},
		RoleResolver: func(context.Context, string) ([]string, error) { return []string{"u1", "u2"}, nil },
	})
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "role:admin", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got.Kind == "k"
	})
	mu.Lock()
	defer mu.Unlock()
	if got.To != "role:admin" || got.UserID != "" || got.Role != "admin" {
		t.Fatalf("static role webhook body = %#v", got)
	}
}

func TestDirectUserWildcardWebhookKeepsUserID(t *testing.T) {
	for _, to := range []string{"user:alice", "alice"} {
		t.Run(to, func(t *testing.T) {
			var mu sync.Mutex
			var got notify.Item
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { _ = r.Body.Close() }()
				var item notify.Item
				_ = json.NewDecoder(r.Body).Decode(&item)
				mu.Lock()
				got = item
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)
			svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
			upsert(t, svc, "all", "*", srv.URL, true)
			runSvc(t, svc)
			if err := svc.Notify(context.Background(), to, "k", nil); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return got.Kind == "k"
			})
			mu.Lock()
			defer mu.Unlock()
			if got.To != to || got.UserID != "alice" {
				t.Fatalf("direct wildcard webhook body = %#v", got)
			}
		})
	}
}

func TestRoleFanOutRoleAndWildcardWebhooksOmitMemberUserID(t *testing.T) {
	var mu sync.Mutex
	got := map[string]notify.Item{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		var item notify.Item
		_ = json.NewDecoder(r.Body).Decode(&item)
		mu.Lock()
		got[r.URL.Path] = item
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	svc, _ := openNotify(t, notify.Config{
		WebhookKey:   testKey,
		RoleResolver: func(context.Context, string) ([]string, error) { return []string{"u1", "u2"}, nil },
	})
	upsert(t, svc, "ra", "role:admin", srv.URL+"/role", true)
	upsert(t, svc, "all", "*", srv.URL+"/all", true)
	upsert(t, svc, "u1", "user:u1", srv.URL+"/u1", true)
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "role:admin", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got["/role"].Kind == "k" && got["/all"].Kind == "k" && got["/u1"].Kind == "k"
	})
	mu.Lock()
	defer mu.Unlock()
	if got["/role"].To != "role:admin" || got["/role"].UserID != "" || got["/all"].To != "role:admin" || got["/all"].UserID != "" {
		t.Fatalf("role/wildcard bodies = %#v", got)
	}
	if got["/u1"].To != "role:admin" || got["/u1"].UserID != "u1" {
		t.Fatalf("member webhook body = %#v", got["/u1"])
	}
}

func TestDirectUserMessageKeepsMultipleWebhooks(t *testing.T) {
	rec := newRecorder(t, 200)
	svc, _ := openNotify(t, notify.Config{WebhookKey: testKey})
	upsert(t, svc, "a", "user:alice", rec.srv.URL+"/a", true)
	upsert(t, svc, "b", "user:alice", rec.srv.URL+"/b", true)
	runSvc(t, svc)
	if err := svc.Notify(context.Background(), "user:alice", "k", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return rec.count("/a") == 1 && rec.count("/b") == 1 })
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

func TestWebhookHeadersEncryptedAtRest(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotCustom string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Webhook-Secret")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	svc, path := openNotify(t, notify.Config{WebhookKey: testKey, WebhookRetryInitialInterval: time.Millisecond})
	ctx := context.Background()
	authVal := "Bearer super-secret-token"
	customVal := "custom-val"
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "hsec", Target: "*", URL: srv.URL, Secret: testSecret,
		Headers: map[string]string{"Authorization": authVal, "X-Webhook-Secret": customVal}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var hdrJSON string
	var hdrCT, hdrNonce, secCT, secNonce []byte
	if err := db.QueryRow(`SELECT headers_json, headers_ct, headers_nonce, secret_ct, secret_nonce FROM webhooks WHERE id='hsec'`).
		Scan(&hdrJSON, &hdrCT, &hdrNonce, &secCT, &secNonce); err != nil {
		t.Fatal(err)
	}
	if hdrJSON != "{}" {
		t.Fatalf("headers_json = %q, want {}", hdrJSON)
	}
	if len(hdrCT) == 0 || len(hdrNonce) == 0 {
		t.Fatalf("headers ciphertext/nonce empty: ct=%x nonce=%x", hdrCT, hdrNonce)
	}
	for _, needle := range []string{"Bearer", "super-secret-token", customVal} {
		if strings.Contains(hdrJSON, needle) || bytes.Contains(hdrCT, []byte(needle)) {
			t.Fatalf("stored headers leaked %q: json=%q ct=%x", needle, hdrJSON, hdrCT)
		}
	}

	list, err := svc.ListWebhooks(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	listJSON, _ := json.Marshal(list)
	getInfo, err := svc.GetWebhook(ctx, "hsec")
	if err != nil {
		t.Fatal(err)
	}
	getJSON, _ := json.Marshal(getInfo)
	if strings.Join(list[0].HeaderNames, ",") != "Authorization,X-Webhook-Secret" {
		t.Fatalf("HeaderNames = %v", list[0].HeaderNames)
	}
	for _, needle := range []string{"Bearer", "super-secret-token", customVal} {
		if strings.Contains(string(listJSON), needle) || strings.Contains(string(getJSON), needle) {
			t.Fatalf("redacted view leaked %q: list=%s get=%s", needle, listJSON, getJSON)
		}
	}

	if err := svc.TestWebhook(ctx, "hsec"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gotAuth != authVal || gotCustom != customVal {
		t.Fatalf("delivered headers = (%q, %q), want (%q, %q)", gotAuth, gotCustom, authVal, customVal)
	}
	mu.Unlock()

	// Domain separation: secret ciphertext/nonce cannot decrypt as headers.
	if _, err := db.Exec(`UPDATE webhooks SET headers_ct = ?, headers_nonce = ? WHERE id='hsec'`, secCT, secNonce); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetWebhook(ctx, "hsec"); err == nil {
		t.Fatal("expected secret ciphertext swapped into headers_ct to fail decryption")
	}
}

func TestWebhookLegacyPlaintextHeadersReadAndMigrateOnUpdate(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotLegacy string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotLegacy = r.Header.Get("X-Legacy")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	path := filepath.Join(t.TempDir(), "legacy-notify.db")
	rawDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := `CREATE TABLE webhooks (id TEXT PRIMARY KEY, target TEXT NOT NULL, url TEXT NOT NULL, secret_ct BLOB, secret_nonce BLOB, headers_json TEXT NOT NULL DEFAULT '{}', enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	legacyAuth := "Bearer legacy-token"
	legacyCustom := "legacy-custom-val"
	legacyJSON := `{"Authorization":"` + legacyAuth + `","X-Legacy":"` + legacyCustom + `"}`
	if _, err := rawDB.Exec(`INSERT INTO webhooks(id, target, url, headers_json, enabled, created_at, updated_at) VALUES(?, ?, ?, ?, 1, 1000, 1000)`,
		"leg1", "user:alice", srv.URL+"/v1", legacyJSON); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	checkReadAndDeliver := func(svc *notify.Service) {
		t.Helper()
		list, err := svc.ListWebhooks(ctx)
		if err != nil || len(list) != 1 || strings.Join(list[0].HeaderNames, ",") != "Authorization,X-Legacy" {
			t.Fatalf("list = %+v err=%v", list, err)
		}
		listJSON, _ := json.Marshal(list)
		if strings.Contains(string(listJSON), "legacy-token") || strings.Contains(string(listJSON), legacyCustom) {
			t.Fatalf("list leaked legacy header value: %s", listJSON)
		}
		got, err := svc.GetWebhook(ctx, "leg1")
		if err != nil || strings.Join(got.HeaderNames, ",") != "Authorization,X-Legacy" {
			t.Fatalf("get = %+v err=%v", got, err)
		}
		if err := svc.TestWebhook(ctx, "leg1"); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if gotAuth != legacyAuth || gotLegacy != legacyCustom {
			t.Fatalf("delivered legacy headers = (%q, %q), want (%q, %q)", gotAuth, gotLegacy, legacyAuth, legacyCustom)
		}
		gotAuth, gotLegacy = "", ""
	}

	// Readable even without WebhookKey.
	noKeySvc, err := notify.Open(notify.Config{DBPath: path, WebhookRetryInitialInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	checkReadAndDeliver(noKeySvc)
	if err := noKeySvc.Close(); err != nil {
		t.Fatal(err)
	}

	// Readable with WebhookKey, and migrated to ciphertext on next update even when Headers is nil.
	svc, err := notify.Open(notify.Config{DBPath: path, WebhookKey: testKey, WebhookRetryInitialInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	checkReadAndDeliver(svc)

	if _, _, err := svc.SaveWebhook(ctx, notify.WebhookInput{ID: "leg1", URL: srv.URL + "/v2", KeepEnabled: true, UpdateOnly: true}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var hdrJSON string
	var hdrCT, hdrNonce []byte
	if err := db.QueryRow(`SELECT headers_json, headers_ct, headers_nonce FROM webhooks WHERE id='leg1'`).Scan(&hdrJSON, &hdrCT, &hdrNonce); err != nil {
		t.Fatal(err)
	}
	if hdrJSON != "{}" || len(hdrCT) == 0 || len(hdrNonce) == 0 {
		t.Fatalf("legacy row not migrated: json=%q ct=%x nonce=%x", hdrJSON, hdrCT, hdrNonce)
	}
	if strings.Contains(hdrJSON, "Bearer") || strings.Contains(hdrJSON, "legacy-token") || bytes.Contains(hdrCT, []byte("Bearer")) || bytes.Contains(hdrCT, []byte("legacy-token")) {
		t.Fatalf("migrated row leaked plaintext: json=%q ct=%x", hdrJSON, hdrCT)
	}
	checkReadAndDeliver(svc)
}

func TestWebhookHeadersRequireKey(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	_, err := svc.UpsertWebhook(ctx, notify.WebhookInput{
		ID: "h1", Target: "*", URL: "https://example.com",
		Headers: map[string]string{"Authorization": "Bearer secret"},
	})
	if !errors.Is(err, notify.ErrWebhookKeyRequired) {
		t.Fatalf("err = %v, want ErrWebhookKeyRequired", err)
	}
	if list, err := svc.ListWebhooks(ctx); err != nil || len(list) != 0 {
		t.Fatalf("webhook saved despite ErrWebhookKeyRequired: list=%+v err=%v", list, err)
	}

	// Empty headers are allowed without WebhookKey.
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "plain1", Target: "*", URL: "https://example.com"}); err != nil {
		t.Fatalf("nil headers rejected without key: %v", err)
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "plain2", Target: "*", URL: "https://example.com", Headers: map[string]string{}}); err != nil {
		t.Fatalf("empty headers rejected without key: %v", err)
	}
	if _, err := svc.UpsertWebhook(ctx, notify.WebhookInput{ID: "plain1", Target: "*", URL: "https://example.com", Headers: map[string]string{}}); err != nil {
		t.Fatalf("clearing headers rejected without key: %v", err)
	}
}

func TestWebhookLegacyPlaintextPartialUpdateWithoutKey(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotAuth, gotLegacy string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotLegacy = r.Header.Get("X-Legacy")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	path := filepath.Join(t.TempDir(), "legacy-partial-no-key.db")
	rawDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := `CREATE TABLE webhooks (id TEXT PRIMARY KEY, target TEXT NOT NULL, url TEXT NOT NULL, secret_ct BLOB, secret_nonce BLOB, headers_json TEXT NOT NULL DEFAULT '{}', enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	legacyAuth := "Bearer legacy-token"
	legacyCustom := "legacy-val"
	legacyJSON := `{"Authorization":"` + legacyAuth + `","X-Legacy":"` + legacyCustom + `"}`
	if _, err := rawDB.Exec(
		`INSERT INTO webhooks(id, target, url, secret_ct, secret_nonce, headers_json, enabled, created_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, 1, 1000, 1000)`,
		"leg1", "user:alice", srv.URL+"/v1", []byte("dummy-ct"), []byte("dummy-nonce"), legacyJSON,
	); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	svc, err := notify.Open(notify.Config{DBPath: path, WebhookRetryInitialInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	ctx := context.Background()
	wantHeaders := "Authorization,X-Legacy"

	// 1. Update URL only.
	info, created, err := svc.SaveWebhook(ctx, notify.WebhookInput{ID: "leg1", URL: srv.URL + "/v2", KeepEnabled: true, UpdateOnly: true})
	if err != nil || created || info.URL != srv.URL+"/v2" || info.Target != "user:alice" || !info.Enabled || !info.HasSecret || strings.Join(info.HeaderNames, ",") != wantHeaders {
		t.Fatalf("update url = %+v created=%t err=%v", info, created, err)
	}

	// 2. Update Target only.
	info, created, err = svc.SaveWebhook(ctx, notify.WebhookInput{ID: "leg1", Target: "role:ops", KeepEnabled: true, UpdateOnly: true})
	if err != nil || created || info.URL != srv.URL+"/v2" || info.Target != "role:ops" || !info.Enabled || !info.HasSecret || strings.Join(info.HeaderNames, ",") != wantHeaders {
		t.Fatalf("update target = %+v created=%t err=%v", info, created, err)
	}

	// 3. Update Enabled only.
	info, created, err = svc.SaveWebhook(ctx, notify.WebhookInput{ID: "leg1", Enabled: false, UpdateOnly: true})
	if err != nil || created || info.URL != srv.URL+"/v2" || info.Target != "role:ops" || info.Enabled || !info.HasSecret || strings.Join(info.HeaderNames, ",") != wantHeaders {
		t.Fatalf("update enabled = %+v created=%t err=%v", info, created, err)
	}

	// 4. Clear secret only.
	info, created, err = svc.SaveWebhook(ctx, notify.WebhookInput{ID: "leg1", ClearSecret: true, KeepEnabled: true, UpdateOnly: true})
	if err != nil || created || info.URL != srv.URL+"/v2" || info.Target != "role:ops" || info.Enabled || info.HasSecret || strings.Join(info.HeaderNames, ",") != wantHeaders {
		t.Fatalf("clear secret = %+v created=%t err=%v", info, created, err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var hdrJSON string
	var hdrCT, hdrNonce, secCT, secNonce []byte
	checkDB := func(label string) {
		t.Helper()
		if err := db.QueryRow(`SELECT headers_json, headers_ct, headers_nonce, secret_ct, secret_nonce FROM webhooks WHERE id='leg1'`).
			Scan(&hdrJSON, &hdrCT, &hdrNonce, &secCT, &secNonce); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if hdrJSON != legacyJSON || len(hdrCT) != 0 || len(hdrNonce) != 0 {
			t.Fatalf("%s: headers mutated: json=%q ct=%x nonce=%x", label, hdrJSON, hdrCT, hdrNonce)
		}
		if len(secCT) != 0 || len(secNonce) != 0 {
			t.Fatalf("%s: secret not cleared: ct=%x nonce=%x", label, secCT, secNonce)
		}
	}
	checkDB("after partial updates")

	// Read views remain available with preserved header names and redacted values.
	got, err := svc.GetWebhook(ctx, "leg1")
	if err != nil || got.URL != srv.URL+"/v2" || got.Target != "role:ops" || got.Enabled || got.HasSecret || strings.Join(got.HeaderNames, ",") != wantHeaders {
		t.Fatalf("get after partial updates = %+v err=%v", got, err)
	}
	list, err := svc.ListWebhooks(ctx)
	if err != nil || len(list) != 1 || list[0].URL != srv.URL+"/v2" || list[0].Target != "role:ops" || list[0].Enabled || list[0].HasSecret || strings.Join(list[0].HeaderNames, ",") != wantHeaders {
		t.Fatalf("list after partial updates = %+v err=%v", list, err)
	}
	gotJSON, _ := json.Marshal(got)
	listJSON, _ := json.Marshal(list)
	for _, needle := range []string{"legacy-token", legacyCustom} {
		if strings.Contains(string(gotJSON), needle) || strings.Contains(string(listJSON), needle) {
			t.Fatalf("redacted read leaked %q: get=%s list=%s", needle, gotJSON, listJSON)
		}
	}

	// Delivery uses the updated URL and preserved plaintext headers.
	if err := svc.TestWebhook(ctx, "leg1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gotPath != "/v2" || gotAuth != legacyAuth || gotLegacy != legacyCustom {
		mu.Unlock()
		t.Fatalf("delivered = (path=%q, auth=%q, legacy=%q), want (/v2, %q, %q)", gotPath, gotAuth, gotLegacy, legacyAuth, legacyCustom)
	}
	mu.Unlock()

	// Explicit non-empty Headers still requires WebhookKey and leaves DB unchanged.
	if _, _, err := svc.SaveWebhook(ctx, notify.WebhookInput{
		ID: "leg1", Headers: map[string]string{"X-New": "1"}, KeepEnabled: true, UpdateOnly: true,
	}); !errors.Is(err, notify.ErrWebhookKeyRequired) {
		t.Fatalf("explicit headers update err = %v, want ErrWebhookKeyRequired", err)
	}
	checkDB("after rejected explicit headers update")
}
