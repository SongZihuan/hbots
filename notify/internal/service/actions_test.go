package service_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	notify "github.com/SongZihuan/hbots/notify/internal/service"
	_ "modernc.org/sqlite"
)

func sampleActions() []notify.Action {
	return []notify.Action{
		{Label: "通过", Pipeline: "ticket.approve", Params: map[string]any{"id": "t-1"}},
		{Label: "拒绝", Pipeline: "ticket.reject", Params: map[string]any{"id": "t-1"}},
	}
}

func TestActionsRoundTripInboxAndWebhook(t *testing.T) {
	var mu sync.Mutex
	var got notify.Item
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(raw, &got)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	svc, _ := openNotify(t, notify.Config{Webhooks: []notify.WebhookConfig{{URL: srv.URL}}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()

	actions := sampleActions()
	if err := svc.Send(context.Background(), notify.Message{
		To: "user:alice", Kind: "pr.triage.approval_required",
		Payload: map[string]any{"ticket_id": "t-1"}, Actions: actions,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	actions[0].Label = "mutated"
	actions[0].Params["id"] = "mutated"

	items, err := svc.List(context.Background(), notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %#v err=%v", items, err)
	}
	assertActions(t, items[0].Actions, "t-1")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ready := got.Kind != ""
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
	assertActions(t, got.Actions, "t-1")
	if got.Payload["ticket_id"] != "t-1" {
		t.Fatalf("webhook payload = %#v", got.Payload)
	}
}

func TestRejectInvalidActions(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	cases := []any{
		"approve",
		[]any{"通过"},
		[]any{map[string]any{"pipeline": "ticket.approve"}},
		[]any{map[string]any{"label": "通过"}},
		[]any{map[string]any{"label": "  ", "pipeline": "ticket.approve"}},
		[]any{map[string]any{"label": "通过", "pipeline": "ticket.approve", "params": "t-1"}},
		[]any{map[string]any{"label": "通过", "pipeline": "ticket.approve", "extra": true}},
		[]any{map[string]any{"label": 1, "pipeline": "ticket.approve"}},
	}
	for _, actions := range cases {
		if err := svc.Send(ctx, notify.Message{To: "alice", Kind: "ping", Actions: actions}); err == nil {
			t.Fatalf("expected invalid actions %#v to fail", actions)
		}
	}
	items, err := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 0 {
		t.Fatalf("invalid actions must not store inbox items: %#v err=%v", items, err)
	}
}

func TestMessagesWithoutActionsStayCompatible(t *testing.T) {
	svc, _ := openNotify(t, notify.Config{})
	ctx := context.Background()
	if err := svc.Notify(ctx, "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if err := svc.Send(ctx, notify.Message{To: "alice", Kind: "ping", Payload: map[string]any{"n": 2}, Actions: []any{}}); err != nil {
		t.Fatalf("Send empty actions: %v", err)
	}
	items, err := svc.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 2 || items[0].Actions != nil || items[1].Actions != nil {
		t.Fatalf("messages without actions: %#v err=%v", items, err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	legacy := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", legacy)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE inbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, recipient TEXT NOT NULL, user_id TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, payload TEXT NOT NULL DEFAULT 'null', read INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatalf("create legacy inbox: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inbox(recipient, user_id, role, kind, payload, read) VALUES('alice', 'alice', '', 'legacy', '{"n":3}', 0)`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	reloaded, err := notify.Open(notify.Config{DBPath: legacy})
	if err != nil {
		t.Fatalf("Open legacy: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	got, err := reloaded.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(got) != 1 || got[0].Kind != "legacy" || got[0].Payload["n"] != float64(3) || got[0].Actions != nil {
		t.Fatalf("legacy inbox: %#v err=%v", got, err)
	}
	if err := reloaded.Send(ctx, notify.Message{To: "alice", Kind: "approve", Actions: sampleActions()}); err != nil {
		t.Fatalf("Send after migrate: %v", err)
	}
	got, err = reloaded.List(ctx, notify.ListQuery{UserID: "alice"})
	if err != nil || len(got) != 2 {
		t.Fatalf("migrated list: %#v err=%v", got, err)
	}
	assertActions(t, got[1].Actions, "t-1")
}

func TestLegacyWebhookDeliversMessagesWithoutActions(t *testing.T) {
	var mu sync.Mutex
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = append([]byte(nil), raw...)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	svc, _ := openNotify(t, notify.Config{Webhooks: []notify.WebhookConfig{{URL: srv.URL}}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	if err := svc.Notify(context.Background(), "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ready := len(body) > 0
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
	var item notify.Item
	if err := json.Unmarshal(body, &item); err != nil || item.Kind != "ping" || item.Actions != nil {
		t.Fatalf("webhook without actions: %s err=%v item=%#v", body, err, item)
	}
}

func assertActions(t *testing.T, got []notify.Action, ticketID string) {
	t.Helper()
	if len(got) != 2 || got[0].Label != "通过" || got[0].Pipeline != "ticket.approve" || got[1].Label != "拒绝" || got[1].Pipeline != "ticket.reject" {
		t.Fatalf("actions = %#v", got)
	}
	if got[0].Params["id"] != ticketID || got[1].Params["id"] != ticketID {
		t.Fatalf("action params = %#v", got)
	}
}
