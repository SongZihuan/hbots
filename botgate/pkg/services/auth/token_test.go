package auth_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

func TestIssuePersistsHashOnlyAndReloads(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tokens.json")
	store, err := auth.OpenTokenStore(path)
	if err != nil {
		t.Fatalf("OpenTokenStore: %v", err)
	}

	plain, rec, err := store.Issue(ctx, "ops-bot", []string{"bot", "ops"})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if rec.ID == "" || rec.Subject != "ops-bot" || rec.Revoked {
		t.Fatalf("unexpected record: %#v", rec)
	}
	if !strings.HasPrefix(plain, "bg_") || len(plain) < 20 {
		t.Fatalf("unexpected token format")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), plain) {
		t.Fatal("plaintext token must not be persisted")
	}
	if !strings.Contains(string(raw), "sha256:") {
		t.Fatal("expected sha256 hash on disk")
	}

	reloaded, err := auth.OpenTokenStore(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	id, err := reloaded.Verify(ctx, plain)
	if err != nil {
		t.Fatalf("Verify after reload: %v", err)
	}
	if id.ID != "ops-bot" || !id.HasRole("ops") {
		t.Fatalf("unexpected identity: %#v", id)
	}
}

func TestVerifyRejectsUnknownAndRevokedTokens(t *testing.T) {
	ctx := context.Background()
	store, err := auth.OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatalf("OpenTokenStore: %v", err)
	}
	plain, rec, err := store.Issue(ctx, "worker", []string{"bot"})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := store.Verify(ctx, "bg_not-a-real-token"); err != gate.ErrUnauthorized {
		t.Fatalf("expected unauthorized for unknown token, got %v", err)
	}
	if err := store.Revoke(ctx, rec.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := store.Verify(ctx, plain); err != gate.ErrUnauthorized {
		t.Fatalf("expected revoked token to fail, got %v", err)
	}
	listed, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 || !listed[0].Revoked {
		t.Fatalf("expected revoked metadata, got %#v", listed)
	}
}

func TestListReturnsMetadataWithoutSecrets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tokens.json")
	store, err := auth.OpenTokenStore(path)
	if err != nil {
		t.Fatalf("OpenTokenStore: %v", err)
	}
	plain, rec, err := store.Issue(ctx, "label-a", []string{"human"})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	listed, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("expected 1 token, got %d", len(listed))
	}
	got := listed[0]
	if got.ID != rec.ID || got.Subject != "label-a" || got.Revoked || got.CreatedAt.IsZero() {
		t.Fatalf("unexpected list item: %#v", got)
	}
	if len(got.Scopes) != 1 || got.Scopes[0] != "human" {
		t.Fatalf("unexpected scopes: %#v", got.Scopes)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(encoded), plain) || strings.Contains(string(encoded), "sha256:") {
		t.Fatalf("list metadata leaked secret material: %s", encoded)
	}
}

func TestDeleteRemovesToken(t *testing.T) {
	ctx := context.Background()
	store, err := auth.OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatalf("OpenTokenStore: %v", err)
	}
	plain, rec, err := store.Issue(ctx, "tmp", nil)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if err := store.Delete(ctx, rec.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Verify(ctx, plain); err != gate.ErrUnauthorized {
		t.Fatalf("expected deleted token to fail, got %v", err)
	}
	listed, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 0 {
		t.Fatalf("expected empty list after delete, got %#v", listed)
	}
}

func TestTokenFilePermissionsAre0600(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tokens.json")
	store, err := auth.OpenTokenStore(path)
	if err != nil {
		t.Fatalf("OpenTokenStore: %v", err)
	}
	if _, _, err := store.Issue(ctx, "perm", []string{"bot"}); err != nil {
		t.Fatalf("Issue: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600, got %o", info.Mode().Perm())
	}
}

func TestCorruptTokenFileFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := auth.OpenTokenStore(path); err == nil {
		t.Fatal("expected corrupt file to fail")
	}
}

func TestTokenStoreConcurrentIssueAndVerify(t *testing.T) {
	ctx := context.Background()
	store, err := auth.OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatalf("OpenTokenStore: %v", err)
	}

	const n = 8
	plains := make([]string, n)
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			plain, _, err := store.Issue(ctx, "concurrent", []string{"bot"})
			if err != nil {
				errCh <- err
				return
			}
			plains[i] = plain
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Issue: %v", err)
	}

	verifyErr := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := store.Verify(ctx, plains[i]); err != nil {
				verifyErr <- err
			}
		}(i)
	}
	wg.Wait()
	close(verifyErr)
	for err := range verifyErr {
		t.Fatalf("concurrent Verify: %v", err)
	}
}

func TestServiceResolveTokenUsesHashedFileStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	svc := auth.New(filepath.Join(dir, "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}

	plain, rec, err := svc.IssueToken(ctx, "prod-bot", []string{"bot"})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	id, err := svc.ResolveToken(ctx, plain)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if id.ID != "prod-bot" || !id.HasRole("bot") {
		t.Fatalf("unexpected identity: %#v", id)
	}

	listed, err := svc.ListTokens(ctx)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != rec.ID {
		t.Fatalf("unexpected list: %#v", listed)
	}

	if err := svc.RevokeToken(ctx, rec.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := svc.ResolveToken(ctx, plain); err != gate.ErrUnauthorized {
		t.Fatalf("expected revoked file token to fail, got %v", err)
	}
}

func TestFileTokenLoginDoesNotRewriteExistingIdentity(t *testing.T) {
	ctx := context.Background()
	svc := auth.New(filepath.Join(t.TempDir(), "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := svc.Upsert(ctx, &auth.Identity{
		ID: "sales-bot", Source: "local", ExternalID: "sales-bot", Name: "Sales Bot",
		Token: "seed-token", Roles: []string{"bot", "sales"}, ChannelType: "sse",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	plain, _, err := svc.IssueToken(ctx, "sales-bot", []string{"bot"})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	id, err := svc.ResolveToken(ctx, plain)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if id.Name != "Sales Bot" || id.ChannelType != "sse" || !id.HasRole("bot") || id.HasRole("sales") {
		t.Fatalf("unexpected resolved identity: %#v", id)
	}
	id.Name = "Sales Bot Updated"
	if err := svc.Upsert(ctx, id); err != nil {
		t.Fatalf("Upsert after resolve: %v", err)
	}
	if !id.HasRole("bot") || id.HasRole("sales") {
		t.Fatalf("Upsert mutated request roles: %#v", id.Roles)
	}
	stored, err := svc.GetByID(ctx, "sales-bot")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if stored.Name != "Sales Bot Updated" || stored.ChannelType != "sse" || stored.Token != "seed-token" {
		t.Fatalf("file token login rewrote stored identity: %#v", stored)
	}
	if len(stored.Roles) != 2 || stored.Roles[1] != "sales" {
		t.Fatalf("stored roles changed: %#v", stored.Roles)
	}
}

func TestFileTokenBindsExistingSourceExternalIdentity(t *testing.T) {
	ctx := context.Background()
	svc := auth.New(filepath.Join(t.TempDir(), "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := svc.Upsert(ctx, &auth.Identity{
		ID: "legacy-bot", Source: "local", ExternalID: "prod-bot", Name: "Legacy Bot",
		Roles: []string{"bot"}, ChannelType: "sse",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	plain, _, err := svc.IssueToken(ctx, "prod-bot", []string{"ops"})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	id, err := svc.ResolveToken(ctx, plain)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if id.ID != "legacy-bot" || id.Name != "Legacy Bot" {
		t.Fatalf("expected existing source/external identity, got %#v", id)
	}
}

func TestFileTokenDoesNotOverwriteForeignIdentityID(t *testing.T) {
	ctx := context.Background()
	svc := auth.New(filepath.Join(t.TempDir(), "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := svc.Upsert(ctx, &auth.Identity{
		ID: "ops", Source: "oidc", ExternalID: "ext-ops", Name: "Federated Ops",
		Roles: []string{"sso"}, ChannelType: "sse",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	plain, _, err := svc.IssueToken(ctx, "ops", []string{"bot"})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	id, err := svc.ResolveToken(ctx, plain)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if id.ID != "ops" || id.Source != "oidc" || id.Name != "Federated Ops" {
		t.Fatalf("expected existing identity to be preserved, got %#v", id)
	}
	stored, err := svc.GetByID(ctx, "ops")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if stored.Source != "oidc" || stored.ExternalID != "ext-ops" || stored.Name != "Federated Ops" {
		t.Fatalf("foreign identity overwritten: %#v", stored)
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

func TestGenerateTokenIsRandom(t *testing.T) {
	a, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	b, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if a == b {
		t.Fatal("expected distinct random tokens")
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
