package auth

import (
	"path/filepath"
	"testing"
	"time"
)

func TestVerifyAcceptsTicketIssuedHoursAgo(t *testing.T) {
	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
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
	gw, err := NewGateway(svc, []byte("gateway-signing-key"))
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	req := RequestContext{
		Action:      "deploy.apply",
		Target:      "prod/api",
		Params:      map[string]string{"image": "api:1.2.3"},
		RequestedAt: time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC),
	}
	signed, err := gw.Exchange(plain, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	signed.IssuedAt = signed.IssuedAt.Add(-8 * time.Hour)
	signed.Signature = gw.sign(signed)
	if err := gw.Verify(signed, req, RoleAdmin); err != nil {
		t.Fatalf("Verify hours-old ticket: %v", err)
	}
}
