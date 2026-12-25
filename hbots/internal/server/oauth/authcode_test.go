package oauth

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
)

func TestAuthCodeHashOnlyAtomicConsumeAndExpiry(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	authSvc, err := auth.NewService(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("a"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = authSvc.Close() }()

	store, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	want := AuthCode{
		ClientID:            "hbots_client_1",
		UserID:              "u_1",
		RedirectURI:         "https://example.com/cb",
		CodeChallenge:       validTestChallenge,
		CodeChallengeMethod: "S256",
		Resource:            "https://as.example.com/mcp",
		Scope:               "mcp",
	}
	code, err := store.IssueAuthCode(want)
	if err != nil {
		t.Fatalf("IssueAuthCode: %v", err)
	}
	if len(code) != 64 {
		t.Fatalf("code length = %d, want 64", len(code))
	}

	// Verify only SHA-256 hash is stored, never plaintext.
	sum := sha256.Sum256([]byte(code))
	wantHash := hex.EncodeToString(sum[:])
	var storedHash string
	var consumedAt *int64
	if err := store.db.QueryRow(`SELECT code_hash, consumed_at FROM oauth_auth_codes`).Scan(&storedHash, &consumedAt); err != nil {
		t.Fatal(err)
	}
	if storedHash != wantHash || storedHash == code || consumedAt != nil {
		t.Fatalf("unexpected row: hash=%q consumed=%v", storedHash, consumedAt)
	}
	var plaintextHits int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_auth_codes WHERE code_hash = ?`, code).Scan(&plaintextHits); err != nil {
		t.Fatal(err)
	}
	if plaintextHits != 0 {
		t.Fatal("plaintext authorization code must not exist in oauth_auth_codes")
	}

	// auth.Service writes must not affect oauth_auth_codes.
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := authSvc.IssueToken(admin.ID); err != nil {
		t.Fatal(err)
	}

	// Concurrent ConsumeAuthCode calls must allow exactly one success.
	var okCount atomic.Int64
	var got AuthCode
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ac, cErr := store.ConsumeAuthCode(code)
			if cErr == nil {
				okCount.Add(1)
				mu.Lock()
				got = ac
				mu.Unlock()
			} else if !errors.Is(cErr, ErrInvalidAuthCode) {
				t.Errorf("unexpected ConsumeAuthCode err: %v", cErr)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("concurrent consume successes = %d, want 1", okCount.Load())
	}
	if got.ClientID != want.ClientID || got.UserID != want.UserID || got.RedirectURI != want.RedirectURI ||
		got.CodeChallenge != want.CodeChallenge || got.CodeChallengeMethod != "S256" ||
		got.Resource != want.Resource || got.Scope != "mcp" || !got.ExpiresAt.Equal(now.Add(DefaultAuthCodeTTL)) {
		t.Fatalf("consumed AuthCode mismatch: got %+v, want %+v", got, want)
	}

	// Second consume fails.
	if _, err := store.ConsumeAuthCode(code); !errors.Is(err, ErrInvalidAuthCode) {
		t.Fatalf("second ConsumeAuthCode err = %v, want ErrInvalidAuthCode", err)
	}

	// Expired code is rejected.
	expCode, err := store.IssueAuthCode(want)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(DefaultAuthCodeTTL)
	if _, err := store.ConsumeAuthCode(expCode); !errors.Is(err, ErrInvalidAuthCode) {
		t.Fatalf("expired ConsumeAuthCode err = %v, want ErrInvalidAuthCode", err)
	}

	// Reject unsupported challenge method.
	bad := want
	bad.CodeChallengeMethod = "plain"
	if _, err := store.IssueAuthCode(bad); err == nil {
		t.Fatal("expected error for non-S256 code_challenge_method")
	}
}

func TestOpenClientStoreMigratesAuthCodesFamilyID(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := `CREATE TABLE oauth_auth_codes (
		code_hash TEXT PRIMARY KEY,
		client_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		redirect_uri TEXT NOT NULL,
		code_challenge TEXT NOT NULL,
		code_challenge_method TEXT NOT NULL,
		resource TEXT NOT NULL DEFAULT '',
		scope TEXT NOT NULL,
		expires_at INTEGER NOT NULL,
		consumed_at INTEGER
	);`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	unusedCode := "legacy-unused-code"
	consumedCode := "legacy-consumed-code"
	if _, err := rawDB.Exec(
		`INSERT INTO oauth_auth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, code_challenge_method, resource, scope, expires_at, consumed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL), (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		authCodeHash(unusedCode), "c1", "u1", "https://example.com/cb", validTestChallenge, "S256", "https://as.example.com/mcp", "mcp", now.Add(DefaultAuthCodeTTL).Unix(),
		authCodeHash(consumedCode), "c1", "u1", "https://example.com/cb", validTestChallenge, "S256", "https://as.example.com/mcp", "mcp", now.Add(DefaultAuthCodeTTL).Unix(), now.Unix(),
	); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatalf("OpenClientStore migration failed: %v", err)
	}
	store.now = func() time.Time { return now }

	rows, err := store.db.Query(`PRAGMA table_info(oauth_auth_codes)`)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	foundFamilyID := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			_ = store.Close()
			t.Fatal(err)
		}
		if name == "family_id" {
			foundFamilyID = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = store.Close()
		t.Fatal(err)
	}
	_ = rows.Close()
	if !foundFamilyID {
		_ = store.Close()
		t.Fatal("expected family_id column after migration")
	}

	// Pre-existing unconsumed code stays usable.
	ac, err := store.ConsumeAuthCode(unusedCode)
	if err != nil || ac.ClientID != "c1" || ac.UserID != "u1" {
		_ = store.Close()
		t.Fatalf("ConsumeAuthCode(unusedCode) = %+v, err=%v", ac, err)
	}
	// Pre-existing consumed row (family_id NULL) is rejected cleanly.
	if _, err := store.ConsumeAuthCode(consumedCode); !errors.Is(err, ErrInvalidAuthCode) {
		_ = store.Close()
		t.Fatalf("ConsumeAuthCode(consumedCode) = %v, want ErrInvalidAuthCode", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-opening is idempotent.
	store2, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatalf("second OpenClientStore failed: %v", err)
	}
	_ = store2.Close()
}
