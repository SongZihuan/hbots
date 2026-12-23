package service_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	ticket "github.com/SongZihuan/hbots/ticket/internal/service"
	_ "modernc.org/sqlite"
)

type recordedEvent struct {
	name     string
	matchKey string
	payload  map[string]any
}

type recordingSink struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (s *recordingSink) Publish(_ context.Context, name, matchKey string, payload map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := map[string]any{}
	for k, v := range payload {
		copied[k] = v
	}
	s.events = append(s.events, recordedEvent{name: name, matchKey: matchKey, payload: copied})
	return nil
}

func (s *recordingSink) snapshot() []recordedEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recordedEvent, len(s.events))
	copy(out, s.events)
	return out
}

func openService(t *testing.T, sink ticket.EventSink) (*ticket.Service, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ticket.db")
	svc, err := ticket.Open(ticket.Config{DBPath: path}, sink)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, path
}

func TestCreateGetListAndSnapshotIsolation(t *testing.T) {
	svc, _ := openService(t, nil)
	input := map[string]any{
		"head_sha":  "abc123",
		"pr_number": 42,
		"nested":    map[string]any{"env": "prod"},
	}
	created, err := svc.Create("release-approver", "ship api", input)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == "" || created.Status != ticket.StatusPending {
		t.Fatalf("unexpected created ticket: %#v", created)
	}
	if created.ApproverRole != "release-approver" || created.Summary != "ship api" {
		t.Fatalf("unexpected identity fields: %#v", created)
	}
	if created.DecidedBy != "" || created.DecisionNote != "" {
		t.Fatalf("pending ticket should not record a decision: %#v", created)
	}

	input["head_sha"] = "mutated"
	input["nested"].(map[string]any)["env"] = "dev"
	created.Snapshot["head_sha"] = "from-return"
	created.Snapshot["nested"].(map[string]any)["env"] = "from-return"

	labels := []string{"keep"}
	meta := map[string]string{"k": "v"}
	typed, err := svc.Create("ops", "typed snapshot", map[string]any{"labels": labels, "meta": meta})
	if err != nil {
		t.Fatalf("Create typed snapshot: %v", err)
	}
	labels[0] = "mutated"
	meta["k"] = "mutated"
	typedGot, err := svc.Get(typed.ID)
	if err != nil {
		t.Fatalf("Get typed snapshot: %v", err)
	}
	gotLabels, _ := typedGot.Snapshot["labels"].([]any)
	gotMeta, _ := typedGot.Snapshot["meta"].(map[string]any)
	if len(gotLabels) != 1 || gotLabels[0] != "keep" || gotMeta["k"] != "v" {
		t.Fatalf("typed nested snapshot mutated by caller: %#v", typedGot.Snapshot)
	}

	got, err := svc.Get(created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Snapshot["head_sha"] != "abc123" {
		t.Fatalf("snapshot mutated by caller: %#v", got.Snapshot)
	}
	nested, _ := got.Snapshot["nested"].(map[string]any)
	if nested["env"] != "prod" {
		t.Fatalf("nested snapshot mutated by caller: %#v", got.Snapshot)
	}

	other, err := svc.Create("ops", "rotate key", map[string]any{"head_sha": "def"})
	if err != nil {
		t.Fatalf("Create other: %v", err)
	}
	all, err := svc.List("", "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 tickets, got %d", len(all))
	}
	pending, err := svc.List(ticket.StatusPending, "release-approver")
	if err != nil {
		t.Fatalf("List filtered: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != created.ID {
		t.Fatalf("unexpected filtered list: %#v", pending)
	}
	if _, err := svc.Get(other.ID); err != nil {
		t.Fatalf("Get other: %v", err)
	}
	if _, err := svc.Create("  ", "missing role", nil); err == nil {
		t.Fatal("expected empty approver_role to fail")
	}
}

func TestApproveRejectFlowAndReentryGuard(t *testing.T) {
	svc, _ := openService(t, nil)
	ctx := context.Background()
	approvedTicket, err := svc.Create("release-approver", "ship api", map[string]any{"head_sha": "abc"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	rejectedTicket, err := svc.Create("release-approver", "hold api", map[string]any{"head_sha": "def"})
	if err != nil {
		t.Fatalf("Create reject target: %v", err)
	}

	approved, err := svc.Approve(ctx, approvedTicket.ID, "alice", []string{"ops", "release-approver"}, "lgtm")
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved.Status != ticket.StatusApproved || approved.DecidedBy != "alice" || approved.DecisionNote != "lgtm" {
		t.Fatalf("unexpected approved ticket: %#v", approved)
	}
	if _, err := svc.Approve(ctx, approvedTicket.ID, "alice", []string{"release-approver"}, "again"); err == nil {
		t.Fatal("expected repeated approve to fail")
	}
	if _, err := svc.Reject(ctx, approvedTicket.ID, "alice", []string{"release-approver"}, "no"); err == nil {
		t.Fatal("expected reject after approve to fail")
	}

	rejected, err := svc.Reject(ctx, rejectedTicket.ID, "bob", []string{"release-approver"}, "not ready")
	if err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if rejected.Status != ticket.StatusRejected || rejected.DecidedBy != "bob" || rejected.DecisionNote != "not ready" {
		t.Fatalf("unexpected rejected ticket: %#v", rejected)
	}
	if _, err := svc.Reject(ctx, rejectedTicket.ID, "bob", []string{"release-approver"}, "again"); err == nil {
		t.Fatal("expected repeated reject to fail")
	}
	if _, err := svc.Approve(ctx, rejectedTicket.ID, "bob", []string{"release-approver"}, "late"); err == nil {
		t.Fatal("expected approve after reject to fail")
	}
}

func TestApproveRejectRejectsMismatchedRole(t *testing.T) {
	svc, _ := openService(t, nil)
	ctx := context.Background()
	created, err := svc.Create("release-approver", "ship api", map[string]any{"head_sha": "abc"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Approve(ctx, created.ID, "mallory", []string{"ops"}, "nope"); err == nil {
		t.Fatal("expected mismatched role approve to fail")
	}
	if _, err := svc.Reject(ctx, created.ID, "mallory", []string{"Release-Approver"}, "nope"); err == nil {
		t.Fatal("expected case-mismatched role reject to fail")
	}
	got, err := svc.Get(created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != ticket.StatusPending {
		t.Fatalf("unauthorized decision mutated status: %#v", got)
	}
}

func TestReloadRestoresTickets(t *testing.T) {
	svc, path := openService(t, nil)
	created, err := svc.Create("release-approver", "ship api", map[string]any{
		"head_sha": "abc", "pr_number": 7, "build_id": int64(9007199254740993),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Approve(context.Background(), created.ID, "alice", []string{"release-approver"}, "ok"); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	assertOwnerOnly(t, path)
	assertOwnerOnly(t, path+"-wal")
	assertOwnerOnly(t, path+"-shm")

	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reloaded, err := ticket.Open(ticket.Config{DBPath: path}, nil)
	if err != nil {
		t.Fatalf("reload Open: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	got, err := reloaded.Get(created.ID)
	if err != nil {
		t.Fatalf("Get after reload: %v", err)
	}
	if got.Status != ticket.StatusApproved || got.DecidedBy != "alice" || got.Snapshot["head_sha"] != "abc" {
		t.Fatalf("unexpected reloaded ticket: %#v", got)
	}
	if numberString(got.Snapshot["pr_number"]) != "7" || numberString(got.Snapshot["build_id"]) != "9007199254740993" {
		t.Fatalf("reloaded snapshot numbers changed: %#v", got.Snapshot)
	}
	if _, err := reloaded.Approve(context.Background(), created.ID, "alice", []string{"release-approver"}, "again"); err == nil {
		t.Fatal("expected reloaded store to reject repeated approve")
	}
}

func TestDecisionEventsAndNilSink(t *testing.T) {
	sink := &recordingSink{}
	svc, _ := openService(t, sink)
	ctx := context.Background()
	approvedTicket, err := svc.Create("release-approver", "ship api", map[string]any{"head_sha": "abc"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	rejectedTicket, err := svc.Create("ops", "rotate key", map[string]any{"head_sha": "def"})
	if err != nil {
		t.Fatalf("Create reject target: %v", err)
	}

	if _, err := svc.Approve(ctx, approvedTicket.ID, "alice", []string{"release-approver"}, "lgtm"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := svc.Reject(ctx, rejectedTicket.ID, "bob", []string{"ops"}, "hold"); err != nil {
		t.Fatalf("Reject: %v", err)
	}

	events := sink.snapshot()
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %#v", events)
	}
	assertDecisionEvent(t, events[0], "ticket.approved", approvedTicket.ID, ticket.StatusApproved, "alice", "lgtm", "abc")
	assertDecisionEvent(t, events[1], "ticket.rejected", rejectedTicket.ID, ticket.StatusRejected, "bob", "hold", "def")

	snap, _ := events[0].payload["snapshot"].(map[string]any)
	snap["head_sha"] = "tampered"
	got, err := svc.Get(approvedTicket.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Snapshot["head_sha"] != "abc" {
		t.Fatal("event payload snapshot must be an isolated copy")
	}

	nilSvc, _ := openService(t, nil)
	created, err := nilSvc.Create("ops", "nil sink", map[string]any{"head_sha": "xyz"})
	if err != nil {
		t.Fatalf("Create nil sink: %v", err)
	}
	if _, err := nilSvc.Approve(ctx, created.ID, "carol", []string{"ops"}, "ok"); err != nil {
		t.Fatalf("Approve with nil EventSink: %v", err)
	}

	callback := &callbackSink{}
	callbackSvc, _ := openService(t, callback)
	callback.get = callbackSvc.Get
	callbackTicket, err := callbackSvc.Create("ops", "callback", map[string]any{"head_sha": "cb"})
	if err != nil {
		t.Fatalf("Create callback ticket: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := callbackSvc.Approve(ctx, callbackTicket.ID, "dana", []string{"ops"}, "ok")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Approve with callback EventSink: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EventSink callback deadlocked ticket service")
	}
}

type callbackSink struct {
	get func(string) (*ticket.Ticket, error)
}

func (s *callbackSink) Publish(_ context.Context, _, matchKey string, _ map[string]any) error {
	_, err := s.get(matchKey)
	return err
}

func numberString(v any) string {
	switch n := v.(type) {
	case json.Number:
		return n.String()
	default:
		return ""
	}
}

func TestListOrdersByCreatedAt(t *testing.T) {
	svc, path := openService(t, nil)
	var ids []string
	for i := 0; i < 8; i++ {
		created, err := svc.Create("ops", "order", map[string]any{"n": i})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		ids = append(ids, created.ID)
	}
	listed, err := svc.List("", "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != len(ids) {
		t.Fatalf("expected %d tickets, got %d", len(ids), len(listed))
	}
	for i := range listed {
		if listed[i].ID != ids[i] {
			t.Fatalf("List order mismatch at %d: got %s want %s", i, listed[i].ID, ids[i])
		}
		if i > 0 && listed[i].CreatedAt.Before(listed[i-1].CreatedAt) {
			t.Fatalf("List is not chronological: %#v then %#v", listed[i-1].CreatedAt, listed[i].CreatedAt)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rows, err := db.Query(`SELECT created_at FROM tickets`)
	if err != nil {
		t.Fatalf("Query created_at: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var createdAt string
		if err := rows.Scan(&createdAt); err != nil {
			t.Fatalf("Scan created_at: %v", err)
		}
		if len(createdAt) != len("2006-01-02T15:04:05.000000000Z") {
			t.Fatalf("created_at is not fixed-width UTC nanos: %q", createdAt)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
}

func assertOwnerOnly(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat %s: %v", path, err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("%s expected 0600, got %o", path, info.Mode().Perm())
	}
}

func TestOpenRejectsDirectoryWithoutChangingMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ticket.db")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := ticket.Open(ticket.Config{DBPath: dir}, nil); err == nil {
		t.Fatal("expected Open on a directory to fail")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("directory mode changed to %o", info.Mode().Perm())
	}
}

func TestReopenKeepsLiveStoreUsable(t *testing.T) {
	svc, path := openService(t, nil)
	created, err := svc.Create("ops", "live reopen", map[string]any{"head_sha": "abc"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	reopened, err := ticket.Open(ticket.Config{DBPath: path}, nil)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, err := svc.Approve(context.Background(), created.ID, "alice", []string{"ops"}, "ok"); err != nil {
		t.Fatalf("Approve on original store after reopen: %v", err)
	}
	got, err := reopened.Get(created.ID)
	if err != nil {
		t.Fatalf("Get on reopened store: %v", err)
	}
	if got.Status != ticket.StatusApproved {
		t.Fatalf("reopened store missed committed decision: %#v", got)
	}
}

func TestClosedStoreRejectsWrites(t *testing.T) {
	svc, path := openService(t, nil)
	created, err := svc.Create("ops", "rotate key", map[string]any{"head_sha": "abc"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.Approve(context.Background(), created.ID, "alice", []string{"ops"}, "ok"); err == nil {
		t.Fatal("expected approve after Close to fail")
	}
	reloaded, err := ticket.Open(ticket.Config{DBPath: path}, nil)
	if err != nil {
		t.Fatalf("reload Open: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	got, err := reloaded.Get(created.ID)
	if err != nil {
		t.Fatalf("Get after failed persist: %v", err)
	}
	if got.Status != ticket.StatusPending || got.DecidedBy != "" {
		t.Fatalf("failed persist mutated stored ticket: %#v", got)
	}
}

func assertDecisionEvent(t *testing.T, ev recordedEvent, name, id, status, actor, note, sha string) {
	t.Helper()
	if ev.name != name || ev.matchKey != id {
		t.Fatalf("unexpected event identity: %#v", ev)
	}
	if ev.payload["ticket_id"] != id || ev.payload["status"] != status {
		t.Fatalf("unexpected event payload: %#v", ev.payload)
	}
	if ev.payload["decided_by"] != actor || ev.payload["decision_note"] != note {
		t.Fatalf("unexpected decision fields: %#v", ev.payload)
	}
	snap, ok := ev.payload["snapshot"].(map[string]any)
	if !ok || snap["head_sha"] != sha {
		t.Fatalf("unexpected snapshot payload: %#v", ev.payload["snapshot"])
	}
}
