package oauth

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
)

func newTestAuthService(t *testing.T) (*auth.Service, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	svc, err := auth.NewService(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, dbPath
}

func TestGrantManagerIssueConsumeAndNoPlaintext(t *testing.T) {
	svc, _ := newTestAuthService(t)
	if _, err := svc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	user, err := svc.CreateUser("alice", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	gm := NewGrantManager()
	gm.now = func() time.Time { return base }
	gm.BindAuth(svc)

	byName, err := gm.Issue("alice")
	if err != nil {
		t.Fatalf("Issue by name: %v", err)
	}
	if len(byName.Code) != 64 || byName.UserID != user.ID || byName.Username != "alice" || !byName.ExpiresAt.Equal(base.Add(DefaultGrantTTL)) {
		t.Fatalf("unexpected grant response: %+v", byName)
	}

	byID, err := gm.Issue(user.ID)
	if err != nil {
		t.Fatalf("Issue by ID: %v", err)
	}
	if byID.Code == byName.Code || byID.UserID != user.ID || byID.Username != "alice" {
		t.Fatalf("unexpected grant response by ID: %+v", byID)
	}

	// Ensure memory stores only SHA-256 hashes, never plaintext codes.
	wantHash := sha256.Sum256([]byte(byName.Code))
	foundHash := false
	for _, e := range gm.entries {
		if e.hash == wantHash {
			foundHash = true
		}
		if strings.Contains(e.userID, byName.Code) || strings.Contains(e.username, byName.Code) {
			t.Fatal("plaintext code leaked into grant entry metadata")
		}
	}
	if !foundHash {
		t.Fatal("expected SHA-256 digest of issued code in memory")
	}

	// Wrong code fails without removing valid entries.
	if _, err := gm.Consume("deadbeef"); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("invalid code err = %v, want ErrGrantInvalidCode", err)
	}

	// Consume succeeds once and immediately deletes the code.
	got, err := gm.Consume(byName.Code)
	if err != nil || got.UserID != user.ID || got.Username != "alice" {
		t.Fatalf("first Consume = %+v, err=%v", got, err)
	}
	if _, err := gm.Consume(byName.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("second Consume err = %v, want ErrGrantInvalidCode", err)
	}
	if got2, err := gm.Consume(byID.Code); err != nil || got2.UserID != user.ID {
		t.Fatalf("Consume byID = %+v, err=%v", got2, err)
	}
}

func TestGrantManagerExpirationAndUnbind(t *testing.T) {
	svc, _ := newTestAuthService(t)
	if _, err := svc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser("alice", []string{"user"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	gm := NewGrantManager()
	gm.now = func() time.Time { return now }
	gm.BindAuth(svc)

	res, err := gm.Issue("alice")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(DefaultGrantTTL)
	if _, err := gm.Consume(res.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("expired Consume err = %v, want ErrGrantInvalidCode", err)
	}

	// Unbinding clears in-memory entries and reports not ready.
	if _, err := gm.Issue("alice"); err != nil {
		t.Fatal(err)
	}
	gm.BindAuth(nil)
	if len(gm.entries) != 0 {
		t.Fatalf("expected entries cleared on unbind, got %d", len(gm.entries))
	}
	if _, err := gm.Issue("alice"); !errors.Is(err, ErrGrantNotReady) {
		t.Fatalf("Issue after unbind err = %v, want ErrGrantNotReady", err)
	}
	if _, err := gm.Consume("anything"); !errors.Is(err, ErrGrantNotReady) {
		t.Fatalf("Consume after unbind err = %v, want ErrGrantNotReady", err)
	}
}

func TestGrantManagerRejectionsAndHTTP(t *testing.T) {
	gm := NewGrantManager()
	if _, err := gm.Issue("alice"); !errors.Is(err, ErrGrantNotReady) {
		t.Fatalf("unready Issue err = %v", err)
	}
	if _, err := gm.Issue("   "); !errors.Is(err, ErrGrantUserRequired) {
		t.Fatalf("empty user err = %v", err)
	}

	svc, _ := newTestAuthService(t)
	admin, err := svc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := svc.CreateUser("alice", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := svc.CreateUser("bob", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FreezeUser(frozen.ID); err != nil {
		t.Fatal(err)
	}
	dup1, err := svc.CreateUser("dup", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser("dup", []string{"user"}); err != nil {
		t.Fatal(err)
	}
	gm.BindAuth(svc)

	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"ok_by_name", `{"user":"alice"}`, http.StatusOK},
		{"ok_by_id", `{"user":"` + dup1.ID + `"}`, http.StatusOK},
		{"reject_admin_name", `{"user":"admin"}`, http.StatusForbidden},
		{"reject_admin_id", `{"user":"` + admin.ID + `"}`, http.StatusForbidden},
		{"reject_frozen_name", `{"user":"bob"}`, http.StatusConflict},
		{"reject_frozen_id", `{"user":"` + frozen.ID + `"}`, http.StatusConflict},
		{"reject_ambiguous", `{"user":"dup"}`, http.StatusConflict},
		{"reject_missing", `{"user":"nobody"}`, http.StatusNotFound},
		{"reject_empty_user", `{}`, http.StatusBadRequest},
		{"reject_empty_body", ``, http.StatusBadRequest},
		{"reject_bad_json", `{bad`, http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/oauth/grant", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			gm.HandleControlIssue(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d body=%s, want %d", w.Code, w.Body.String(), tc.wantStatus)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
			}
			if tc.wantStatus == http.StatusOK {
				var out GrantIssueResponse
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if len(out.Code) != 64 || out.UserID == "" || out.Username == "" || out.ExpiresAt.IsZero() {
					t.Fatalf("unexpected payload: %+v", out)
				}
			} else if !strings.Contains(w.Body.String(), `"error"`) {
				t.Fatalf("expected error json, got %s", w.Body.String())
			}
		})
	}
	// Verify alice ID still works cleanly via direct Issue.
	if _, err := gm.Issue(alice.ID); err != nil {
		t.Fatalf("Issue alice ID: %v", err)
	}
}

func TestGrantManagerConsumeReverifiesUser(t *testing.T) {
	svc, dbPath := newTestAuthService(t)
	if _, err := svc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	alice, err := svc.CreateUser("alice", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	charlie, err := svc.CreateUser("charlie", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	gm := NewGrantManager()
	gm.BindAuth(svc)

	// Frozen after issue: Consume fails and deletes the code permanently.
	frozenCode, err := gm.Issue(alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FreezeUser(alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := gm.Consume(frozenCode.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("Consume frozen err = %v, want ErrGrantInvalidCode", err)
	}
	if len(gm.entries) != 0 {
		t.Fatalf("expected frozen code deleted, got %d entries", len(gm.entries))
	}
	if _, err := svc.UnfreezeUser(alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := gm.Consume(frozenCode.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("Consume frozen code after unfreeze err = %v, want ErrGrantInvalidCode", err)
	}

	// Promoted to admin after issue: Consume fails and deletes the code permanently.
	adminCode, err := gm.Issue(alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetRoles(alice.ID, []string{"user", "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := gm.Consume(adminCode.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("Consume promoted admin err = %v, want ErrGrantInvalidCode", err)
	}
	if len(gm.entries) != 0 {
		t.Fatalf("expected promoted admin code deleted, got %d entries", len(gm.entries))
	}
	if _, err := svc.SetRoles(alice.ID, []string{"user"}); err != nil {
		t.Fatal(err)
	}
	if _, err := gm.Consume(adminCode.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("Consume promoted code after demote err = %v, want ErrGrantInvalidCode", err)
	}

	// Deleted after issue: Consume fails and deletes the code permanently.
	deletedCode, err := gm.Issue(charlie.ID)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`DELETE FROM user_roles WHERE user_id = ?`, charlie.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id = ?`, charlie.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := gm.Consume(deletedCode.Code); !errors.Is(err, ErrGrantInvalidCode) {
		t.Fatalf("Consume deleted user err = %v, want ErrGrantInvalidCode", err)
	}
	if len(gm.entries) != 0 {
		t.Fatalf("expected deleted user code deleted, got %d entries", len(gm.entries))
	}

	// Valid active non-admin user still succeeds normally.
	validCode, err := gm.Issue(alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := gm.Consume(validCode.Code)
	if err != nil || got.UserID != alice.ID || got.Username != "alice" {
		t.Fatalf("Consume valid user = %+v, err=%v", got, err)
	}
}
