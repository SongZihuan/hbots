package oauth

import (
	"bytes"
	"crypto/sha256"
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
