package service_test

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	notify "github.com/SongZihuan/hbots/notify/internal/service"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

func openNotify(t *testing.T, cfg notify.Config) (*notify.Service, string) {
	t.Helper()
	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(t.TempDir(), "notify.db")
	}
	svc, err := notify.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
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

func TestListMergedUserAndRolesMixedStorage(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "notify.db")
	ctx := context.Background()

	// Phase 1: shared role inbox storage (no RoleResolver).
	shared, err := notify.Open(notify.Config{DBPath: dbPath})
	if err != nil {
		t.Fatalf("Open shared: %v", err)
	}
	if err := shared.Notify(ctx, "user:alice", "direct-1", nil); err != nil {
		t.Fatalf("Notify direct-1: %v", err)
	}
	if err := shared.Notify(ctx, "role:ops", "shared-ops", nil); err != nil {
		t.Fatalf("Notify shared-ops: %v", err)
	}
	if err := shared.Notify(ctx, "role:billing", "shared-billing", nil); err != nil {
		t.Fatalf("Notify shared-billing: %v", err)
	}
	if err := shared.Close(); err != nil {
		t.Fatalf("Close shared: %v", err)
	}

	// Phase 2: reopen same DB with RoleResolver (fan-out storage).
	resolved, err := notify.Open(notify.Config{
		DBPath: dbPath,
		RoleResolver: func(_ context.Context, role string) ([]string, error) {
			if role == "ops" {
				return []string{"alice", "carol"}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Open resolved: %v", err)
	}
	t.Cleanup(func() { _ = resolved.Close() })
	if err := resolved.Notify(ctx, "role:ops", "fanout-ops", nil); err != nil {
		t.Fatalf("Notify fanout-ops: %v", err)
	}

	got, err := resolved.List(ctx, notify.ListQuery{UserID: "alice", Roles: []string{"ops", " ops ", ""}})
	if err != nil {
		t.Fatalf("List merged: %v", err)
	}
	wantKinds := []string{"direct-1", "shared-ops", "fanout-ops"}
	if len(got) != len(wantKinds) {
		t.Fatalf("merged = %#v, want %v", got, wantKinds)
	}
	for i, want := range wantKinds {
		if got[i].Kind != want {
			t.Fatalf("merged[%d] = %#v, want %q", i, got[i], want)
		}
		if got[i].UserID != "" && got[i].UserID != "alice" {
			t.Fatalf("leaked other user item: %#v", got[i])
		}
		if i > 0 && got[i].Seq <= got[i-1].Seq {
			t.Fatalf("merged not ordered by seq: %#v", got)
		}
	}

	delta, err := resolved.List(ctx, notify.ListQuery{UserID: "alice", Roles: []string{"ops"}, SinceSeq: got[0].Seq})
	if err != nil || len(delta) != 2 || delta[0].Kind != "shared-ops" || delta[1].Kind != "fanout-ops" {
		t.Fatalf("merged SinceSeq = %#v, err=%v", delta, err)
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
	path := filepath.Join(t.TempDir(), "notify.db")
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
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatalf("Stat %s: %v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm = %o, want 0600", name, info.Mode().Perm())
		}
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reloaded, err := notify.Open(notify.Config{DBPath: path})
	if err != nil {
		t.Fatalf("reload Open: %v", err)
	}
	t.Cleanup(func() {
		if err := reloaded.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	got, err := reloaded.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(got) != 1 || !got[0].Read || got[0].Kind != "ping" {
		t.Fatalf("reloaded inbox: %#v err=%v", got, err)
	}
	if err := reloaded.Notify(ctx, "user:alice", "ping", map[string]any{"ok": false}); err != nil {
		t.Fatalf("Notify after reload: %v", err)
	}
	got, err = reloaded.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(got) != 2 || got[1].Seq <= got[0].Seq {
		t.Fatalf("seq after reload: %#v err=%v", got, err)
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
		WebhookRetryInitialInterval: time.Millisecond,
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
	deadline := time.Now().Add(3 * time.Second)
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

func TestMarkReadDoesNotCrossRecipients(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{
		RoleResolver: func(context.Context, string) ([]string, error) {
			return []string{"alice", "carol"}, nil
		},
	})
	ctx := context.Background()
	if err := svc.Notify(ctx, "role:ops", "alert", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	items, err := svc.List(ctx, notify.ListQuery{Role: "ops"})
	if err != nil || len(items) != 2 {
		t.Fatalf("role fan-out: %#v err=%v", items, err)
	}
	if err := svc.MarkRead(ctx, "alice", items[0].Seq, items[1].Seq); err != nil {
		t.Fatalf("MarkRead alice: %v", err)
	}
	if err := svc.MarkRead(ctx, "role:ops", items[0].Seq, items[1].Seq); err != nil {
		t.Fatalf("MarkRead role: %v", err)
	}
	if err := svc.MarkRead(ctx, "", items[0].Seq, items[1].Seq); err != nil {
		t.Fatalf("MarkRead empty: %v", err)
	}
	alice, _ := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	carol, _ := svc.List(ctx, notify.ListQuery{UserID: "carol"})
	if len(alice) != 1 || !alice[0].Read {
		t.Fatalf("alice read: %#v", alice)
	}
	if len(carol) != 1 || carol[0].Read {
		t.Fatalf("carol should stay unread: %#v", carol)
	}
}

func TestPayloadCloneIsIndependent(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	payload := map[string]any{"nested": map[string]any{"n": 1}}
	if err := svc.Notify(context.Background(), "alice", "ping", payload); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	payload["nested"].(map[string]any)["n"] = 2
	items, err := svc.List(context.Background(), notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %#v err=%v", items, err)
	}
	nested := items[0].Payload["nested"].(map[string]any)
	if nested["n"] != float64(1) {
		t.Fatalf("stored payload mutated: %#v", items[0].Payload)
	}
	nested["n"] = 3
	again, _ := svc.List(context.Background(), notify.ListQuery{UserID: "alice"})
	if again[0].Payload["nested"].(map[string]any)["n"] != float64(1) {
		t.Fatalf("list payload mutated store: %#v", again[0].Payload)
	}
}

func TestRoleResolverDedupsMembersAndHandlesEmptyOrError(t *testing.T) {
	ctx := context.Background()
	dup, _ := openNotify(t, notify.Config{
		RoleResolver: func(context.Context, string) ([]string, error) {
			return []string{"alice", " alice ", "", "carol", "alice"}, nil
		},
	})
	if err := dup.Notify(ctx, "role:ops", "alert", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify dedup: %v", err)
	}
	alice, err := dup.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(alice) != 1 {
		t.Fatalf("alice copies = %#v err=%v", alice, err)
	}
	carol, err := dup.List(ctx, notify.ListQuery{UserID: "carol"})
	if err != nil || len(carol) != 1 {
		t.Fatalf("carol copies = %#v err=%v", carol, err)
	}
	bob, err := dup.List(ctx, notify.ListQuery{UserID: "bob"})
	if err != nil || len(bob) != 0 {
		t.Fatalf("non-member bob = %#v err=%v", bob, err)
	}

	empty, _ := openNotify(t, notify.Config{
		RoleResolver: func(context.Context, string) ([]string, error) { return nil, nil },
	})
	if err := empty.Notify(ctx, "role:ops", "alert", nil); err != nil {
		t.Fatalf("empty role members should succeed: %v", err)
	}
	if items, err := empty.List(ctx, notify.ListQuery{Role: "ops"}); err != nil || len(items) != 0 {
		t.Fatalf("empty role stored %#v err=%v", items, err)
	}

	failing, _ := openNotify(t, notify.Config{
		RoleResolver: func(context.Context, string) ([]string, error) {
			return nil, errString("role lookup failed")
		},
	})
	if err := failing.Notify(ctx, "role:ops", "alert", nil); err == nil {
		t.Fatal("expected resolver failure to fail Send")
	}
	if items, err := failing.List(ctx, notify.ListQuery{UserID: "alice"}); err != nil || len(items) != 0 {
		t.Fatalf("resolver failure stored %#v err=%v", items, err)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestRejectEmptyPrefixedRecipients(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	if err := svc.Notify(ctx, "user:", "ping", nil); err == nil {
		t.Fatal("expected empty user: to fail")
	}
	if err := svc.Notify(ctx, "role:  ", "ping", nil); err == nil {
		t.Fatal("expected empty role: to fail")
	}
}

func TestRunDrainsQueueAfterRestart(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	svc, _ := openNotify(t, notify.Config{Webhooks: []notify.WebhookConfig{{URL: srv.URL}}})
	if err := svc.Notify(context.Background(), "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hits.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("webhook hits = %d", hits.Load())
	}
}

func TestWebhookRedirectIsFailure(t *testing.T) {
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(dst.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL, http.StatusFound)
	}))
	t.Cleanup(redir.Close)

	var mu sync.Mutex
	var callbacks []notify.WebhookFailure
	svc, _ := openNotify(t, notify.Config{
		Webhooks: []notify.WebhookConfig{{URL: redir.URL}},
		OnWebhookError: func(f notify.WebhookFailure) {
			mu.Lock()
			callbacks = append(callbacks, f)
			mu.Unlock()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	if err := svc.Notify(context.Background(), "alice", "ping", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(callbacks)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(callbacks) != 1 {
		t.Fatalf("expected redirect to fail delivery, callbacks=%#v", callbacks)
	}
}

func TestSendAndListPropagatePayloadCloneErrors(t *testing.T) {
	svc, path := openNotify(t, notify.Config{})
	if err := svc.Notify(context.Background(), "alice", "ping", map[string]any{"n": math.NaN()}); err == nil {
		t.Fatal("expected unencodable payload to fail Send")
	}
	items, err := svc.List(context.Background(), notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 0 {
		t.Fatalf("failed Send must not store inbox items: %#v err=%v", items, err)
	}
	if err := svc.Notify(context.Background(), "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify valid payload: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reloaded, err := notify.Open(notify.Config{DBPath: path})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := reloaded.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	got, err := reloaded.List(context.Background(), notify.ListQuery{UserID: "alice"})
	if err != nil || len(got) != 1 || got[0].Payload["n"] != float64(1) {
		t.Fatalf("List valid payload: %#v err=%v", got, err)
	}
}

func TestMarkReadKeepsUserAndRoleNamespaces(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	if err := svc.Notify(ctx, "ops", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify user ops: %v", err)
	}
	if err := svc.Notify(ctx, "role:ops", "alert", map[string]any{"n": 2}); err != nil {
		t.Fatalf("Notify role ops: %v", err)
	}
	userItems, err := svc.List(ctx, notify.ListQuery{UserID: "ops"})
	if err != nil || len(userItems) != 1 {
		t.Fatalf("user inbox: %#v err=%v", userItems, err)
	}
	roleItems, err := svc.List(ctx, notify.ListQuery{Role: "ops"})
	if err != nil || len(roleItems) != 1 {
		t.Fatalf("role inbox: %#v err=%v", roleItems, err)
	}
	if err := svc.MarkRead(ctx, "role:ops", userItems[0].Seq, roleItems[0].Seq); err != nil {
		t.Fatalf("MarkRead role:ops: %v", err)
	}
	userItems, _ = svc.List(ctx, notify.ListQuery{UserID: "ops"})
	roleItems, _ = svc.List(ctx, notify.ListQuery{Role: "ops"})
	if userItems[0].Read {
		t.Fatal("role:ops must not mark user ops read")
	}
	if !roleItems[0].Read {
		t.Fatal("role:ops should mark role inbox read")
	}
	if err := svc.MarkRead(ctx, "user:ops", userItems[0].Seq, roleItems[0].Seq); err != nil {
		t.Fatalf("MarkRead user:ops: %v", err)
	}
	userItems, _ = svc.List(ctx, notify.ListQuery{UserID: "ops"})
	if !userItems[0].Read {
		t.Fatal("user:ops should mark user ops read")
	}
}

func TestMarkReadRolePrefixedUserID(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	if err := svc.Notify(ctx, "user:role:lead", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	items, err := svc.List(ctx, notify.ListQuery{UserID: "role:lead"})
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %#v err=%v", items, err)
	}
	if err := svc.MarkRead(ctx, "user:role:lead", items[0].Seq); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	items, _ = svc.List(ctx, notify.ListQuery{UserID: "role:lead"})
	if len(items) != 1 || !items[0].Read {
		t.Fatalf("role-prefixed user id was not marked read: %#v", items)
	}
}

func TestOpenRejectsDirectoryDBPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if _, err := notify.Open(notify.Config{DBPath: dir}); err == nil {
		t.Fatal("expected directory db_path to fail Open")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("directory perm = %o, want 0700", info.Mode().Perm())
	}
}

func TestOpenRejectsCorruptInboxSeq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify.db")
	if err := os.WriteFile(path, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := notify.Open(notify.Config{DBPath: path}); err == nil {
		t.Fatal("expected corrupt inbox store to fail Open")
	}
}

func TestCloseRejectsFurtherInboxAccess(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := svc.Notify(context.Background(), "alice", "ping", nil); err == nil {
		t.Fatal("expected Notify after Close to fail")
	}
	if _, err := svc.List(context.Background(), notify.ListQuery{UserID: "alice"}); err == nil {
		t.Fatal("expected List after Close to fail")
	}
}

func TestWebhookSignsStandardHeaders(t *testing.T) {
	const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	wh, err := standardwebhooks.NewWebhook(secret)
	if err != nil {
		t.Fatalf("NewWebhook: %v", err)
	}
	var mu sync.Mutex
	var gotBody []byte
	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = append([]byte(nil), raw...)
		gotHeader = r.Header.Clone()
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	svc, _ := openNotify(t, notify.Config{
		Webhooks: []notify.WebhookConfig{{
			URL:     srv.URL,
			Secret:  secret,
			Headers: map[string]string{"X-Notify-Source": "inbox"},
		}},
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
		ready := len(gotBody) > 0
		mu.Unlock()
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotHeader.Get("X-Notify-Source") != "inbox" {
		t.Fatalf("custom header = %q", gotHeader.Get("X-Notify-Source"))
	}
	if err := wh.Verify(gotBody, gotHeader); err != nil {
		t.Fatalf("Verify: %v headers=%v body=%s", err, gotHeader, gotBody)
	}
}

func TestWebhookMaxRetriesCountsRetries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var callbacks []notify.WebhookFailure
	svc, _ := openNotify(t, notify.Config{
		Webhooks:                    []notify.WebhookConfig{{URL: srv.URL}},
		WebhookMaxRetries:           1,
		WebhookRetryInitialInterval: time.Millisecond,
		OnWebhookError: func(f notify.WebhookFailure) {
			mu.Lock()
			callbacks = append(callbacks, f)
			mu.Unlock()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	if err := svc.Notify(context.Background(), "alice", "ping", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(callbacks)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("WebhookMaxRetries=1 hits = %d, want 2", hits.Load())
	}
}

func TestWebhookRetriesTransientFailureThenSucceeds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var callbacks []notify.WebhookFailure
	svc, _ := openNotify(t, notify.Config{
		Webhooks:                    []notify.WebhookConfig{{URL: srv.URL}},
		WebhookRetryInitialInterval: time.Millisecond,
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
	for time.Now().Before(deadline) && hits.Load() < 3 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("webhook hits = %d, want 3", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(callbacks) != 0 {
		t.Fatalf("unexpected failure callbacks: %#v", callbacks)
	}
}

func TestWebhookDoesNotRetryClientError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var callbacks []notify.WebhookFailure
	svc, _ := openNotify(t, notify.Config{
		Webhooks:                    []notify.WebhookConfig{{URL: srv.URL}},
		WebhookRetryInitialInterval: time.Millisecond,
		OnWebhookError: func(f notify.WebhookFailure) {
			mu.Lock()
			callbacks = append(callbacks, f)
			mu.Unlock()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	if err := svc.Notify(context.Background(), "alice", "ping", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(callbacks)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("client error hits = %d, want 1", hits.Load())
	}
}

func TestWebhookRetryHonorsContextCancel(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	svc, _ := openNotify(t, notify.Config{
		Webhooks:                    []notify.WebhookConfig{{URL: srv.URL}},
		WebhookRetryInitialInterval: 200 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	if err := svc.Notify(context.Background(), "alice", "ping", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("webhook was not attempted")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after ctx cancel during retry")
	}
	if hits.Load() != 1 {
		t.Fatalf("retry continued after cancel, hits=%d", hits.Load())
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
