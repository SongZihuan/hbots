package notify_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/notify"
)

func openNotify(t *testing.T, cfg notify.Config) (*notify.Service, string) {
	t.Helper()
	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(t.TempDir(), "notify.json")
	}
	svc, err := notify.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return svc, cfg.DBPath
}

func TestRouteByUserIDAndRole(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()

	if err := svc.Notify(ctx, "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify user_id: %v", err)
	}
	if err := svc.Send(ctx, notify.Message{To: "user:bob", Kind: "ping", Payload: map[string]any{"n": 2}}); err != nil {
		t.Fatalf("Send user:bob: %v", err)
	}
	if err := svc.Notify(ctx, "role:ops", "alert", map[string]any{"n": 3}); err != nil {
		t.Fatalf("Notify role without resolver: %v", err)
	}

	alice, err := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(alice) != 1 || alice[0].UserID != "alice" || alice[0].Kind != "ping" {
		t.Fatalf("alice inbox: %#v err=%v", alice, err)
	}
	bob, err := svc.List(ctx, notify.ListQuery{UserID: "bob"})
	if err != nil || len(bob) != 1 || bob[0].To != "user:bob" {
		t.Fatalf("bob inbox: %#v err=%v", bob, err)
	}
	ops, err := svc.List(ctx, notify.ListQuery{Role: "ops"})
	if err != nil || len(ops) != 1 || ops[0].Role != "ops" || ops[0].UserID != "" {
		t.Fatalf("role inbox: %#v err=%v", ops, err)
	}

	resolved, _ := openNotify(t, notify.Config{
		RoleResolver: func(_ context.Context, role string) ([]string, error) {
			if role != "ops" {
				t.Fatalf("unexpected role %q", role)
			}
			return []string{"alice", "carol"}, nil
		},
	})
	if err := resolved.Notify(ctx, "role:ops", "alert", map[string]any{"n": 4}); err != nil {
		t.Fatalf("Notify role with resolver: %v", err)
	}
	gotAlice, err := resolved.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(gotAlice) != 1 || gotAlice[0].Role != "ops" {
		t.Fatalf("resolved alice: %#v err=%v", gotAlice, err)
	}
	gotCarol, err := resolved.List(ctx, notify.ListQuery{UserID: "carol"})
	if err != nil || len(gotCarol) != 1 {
		t.Fatalf("resolved carol: %#v err=%v", gotCarol, err)
	}
	gotRole, err := resolved.List(ctx, notify.ListQuery{Role: "ops"})
	if err != nil || len(gotRole) != 2 {
		t.Fatalf("resolved role list: %#v err=%v", gotRole, err)
	}
}

func TestInboxListSinceSeqAndMarkRead(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if err := svc.Notify(ctx, "alice", "ping", map[string]any{"n": i}); err != nil {
			t.Fatalf("Notify %d: %v", i, err)
		}
	}
	all, err := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(all) != 3 {
		t.Fatalf("list all: %#v err=%v", all, err)
	}
	delta, err := svc.List(ctx, notify.ListQuery{UserID: "alice", SinceSeq: all[0].Seq})
	if err != nil || len(delta) != 2 || delta[0].Seq != all[1].Seq {
		t.Fatalf("SinceSeq pull: %#v err=%v", delta, err)
	}
	if err := svc.MarkRead(ctx, "alice", all[0].Seq, all[1].Seq); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	after, err := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || !after[0].Read || !after[1].Read || after[2].Read {
		t.Fatalf("read flags: %#v err=%v", after, err)
	}
}

func TestInboxReloadRestoresState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify.json")
	svc, err := notify.Open(notify.Config{DBPath: path})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	if err := svc.Notify(ctx, "user:alice", "ping", map[string]any{"ok": true}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	items, err := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %#v err=%v", items, err)
	}
	if err := svc.MarkRead(ctx, "alice", items[0].Seq); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("store perm = %o, want 0600", info.Mode().Perm())
	}

	reloaded, err := notify.Open(notify.Config{DBPath: path})
	if err != nil {
		t.Fatalf("reload Open: %v", err)
	}
	got, err := reloaded.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(got) != 1 || !got[0].Read || got[0].Kind != "ping" {
		t.Fatalf("reloaded inbox: %#v err=%v", got, err)
	}
}

func TestWebhookDeliverySuccessAndFailureIsolation(t *testing.T) {
	var okHits atomic.Int32
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		raw, _ := io.ReadAll(r.Body)
		var item notify.Item
		if err := json.Unmarshal(raw, &item); err != nil || item.Kind != "ping" {
			t.Errorf("webhook body: %s err=%v", raw, err)
		}
		okHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(okSrv.Close)

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failSrv.Close)

	var mu sync.Mutex
	var callbacks []notify.WebhookFailure
	svc, _ := openNotify(t, notify.Config{
		Webhooks: []notify.WebhookConfig{
			{URL: failSrv.URL},
			{URL: okSrv.URL},
		},
		OnWebhookError: func(f notify.WebhookFailure) {
			mu.Lock()
			callbacks = append(callbacks, f)
			mu.Unlock()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()

	if err := svc.Notify(context.Background(), "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(callbacks)
		mu.Unlock()
		if okHits.Load() == 1 && n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if okHits.Load() != 1 {
		t.Fatalf("success webhook hits = %d", okHits.Load())
	}
	mu.Lock()
	cb := append([]notify.WebhookFailure(nil), callbacks...)
	mu.Unlock()
	if len(cb) != 1 || cb[0].URL != failSrv.URL {
		t.Fatalf("callbacks: %#v", cb)
	}
	items, err := svc.List(context.Background(), notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 1 {
		t.Fatalf("inbox after webhook failure: %#v err=%v", items, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after ctx cancel")
	}
}

func TestRunHonorsContextCancel(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after ctx cancel")
	}
}
