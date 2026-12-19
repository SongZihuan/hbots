package auth_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

func TestGenerateTokenIsRandomAndUnlikeDemoSeeds(t *testing.T) {
	a, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	b, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if a == b {
		t.Fatalf("expected distinct random tokens, both %q", a)
	}
	if !strings.HasPrefix(a, "bg_") || len(a) < 20 {
		t.Fatalf("unexpected token format %q", a)
	}
	for _, seed := range []string{"bg_bot_7f3a9c", "bg_human_4e8d2b", "bg_webhook_9c2e1a"} {
		if a == seed || b == seed {
			t.Fatalf("generated token collided with demo seed %q", seed)
		}
	}
}

func TestIssueListRevokeToken(t *testing.T) {
	ctx := context.Background()
	svc := auth.New(filepath.Join(t.TempDir(), "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })

	token, err := svc.IssueToken(ctx, &auth.Identity{
		ID:    "admin",
		Name:  "Admin",
		Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	id, err := svc.ResolveToken(ctx, token)
	if err != nil || id.ID != "admin" {
		t.Fatalf("ResolveToken after issue: id=%v err=%v", id, err)
	}

	listed, err := svc.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != "admin" {
		t.Fatalf("unexpected list: %#v", listed)
	}
	if auth.RedactToken(listed[0].Token) == listed[0].Token {
		t.Fatalf("expected redact to hide token, got %q", listed[0].Token)
	}

	if err := svc.RevokeToken(ctx, "admin"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := svc.ResolveToken(ctx, token); err != gate.ErrUnauthorized {
		t.Fatalf("expected revoked token to be unauthorized, got %v", err)
	}
}

func TestIdentitySourceStillConsultedBeforeLocalTokens(t *testing.T) {
	ctx := context.Background()
	svc := auth.New(filepath.Join(t.TempDir(), "auth.db"), stubSource{})
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}

	id, err := svc.ResolveToken(ctx, "external-token")
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if id.Source != "stub" || id.ExternalID != "ext-1" {
		t.Fatalf("expected IdentitySource provisioning, got %#v", id)
	}
}

type stubSource struct{}

func (stubSource) Name() string { return "stub" }

func (stubSource) Verify(_ context.Context, token string) (*auth.Identity, error) {
	if token != "external-token" {
		return nil, gate.ErrUnauthorized
	}
	return &auth.Identity{
		ID:         "ext-1",
		Source:     "stub",
		ExternalID: "ext-1",
		Name:       "External",
		Roles:      []string{"sso"},
	}, nil
}
