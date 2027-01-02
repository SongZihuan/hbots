package service

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestOAuthGrantCannotBeConsumedAtExpiry(t *testing.T) {
	svc, err := New(Config{
		DBPath:  filepath.Join(t.TempDir(), "auth.db"),
		SignKey: bytes.Repeat([]byte("k"), 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	svc.oauthNow = func() time.Time { return now }
	grant, err := svc.IssueOAuthGrant(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(DefaultOAuthGrantTTL)
	if _, err := svc.ConsumeOAuthGrant(grant.Code); !errors.Is(err, ErrOAuthInvalidGrantCode) {
		t.Fatalf("expired grant err = %v", err)
	}
}
