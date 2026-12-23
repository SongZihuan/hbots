package service

import (
	"path/filepath"
	"testing"
	"time"
)

func TestVerifyAcceptsTicketIssuedHoursAgo(t *testing.T) {
	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("gateway-signing-key")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := RequestContext{
		Action:      "deploy.apply",
		Target:      "prod/api",
		Params:      map[string]string{"image": "api:1.2.3"},
		RequestedAt: time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC),
	}
	signed, err := svc.Exchange(plain, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	signed.IssuedAt = signed.IssuedAt.Add(-8 * time.Hour)
	signed.Signature = svc.sign(signed)
	if err := svc.Verify(signed, req, RoleAdmin); err != nil {
		t.Fatalf("Verify hours-old ticket: %v", err)
	}
}
