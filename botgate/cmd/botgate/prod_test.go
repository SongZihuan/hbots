package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/internal/demo"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

func deleteIdentity(t *testing.T, svc *authsvc.Service, id string) error {
	t.Helper()
	return svc.DeleteIdentity(t.Context(), id)
}

func TestProdInitGeneratesRandomCredentials(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prod")
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetContext(t.Context())

	if err := runProdInit(cmd, dir, nil); err != nil {
		t.Fatalf("runProdInit: %v", err)
	}
	text := out.String()
	if strings.Contains(text, demo.DemoBotToken) || strings.Contains(text, demo.DemoHumanToken) {
		t.Fatalf("production init must not reuse demo seed tokens: %s", text)
	}

	svc := authsvc.New(filepath.Join(dir, "data", "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })
	items, err := svc.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 seeded identities, got %d", len(items))
	}
	seen := map[string]struct{}{}
	for _, item := range items {
		if item.Token == "" || item.Token == demo.DemoBotToken || item.Token == demo.DemoHumanToken {
			t.Fatalf("identity %s has non-production token", item.ID)
		}
		if _, dup := seen[item.Token]; dup {
			t.Fatalf("duplicate generated token")
		}
		seen[item.Token] = struct{}{}
		if !strings.Contains(text, item.Token) {
			t.Fatalf("init output should show generated token once for %s", item.ID)
		}
	}

	var out2 bytes.Buffer
	cmd.SetOut(&out2)
	if err := runProdInit(cmd, dir, nil); err != nil {
		t.Fatalf("second init: %v", err)
	}
	if strings.Contains(out2.String(), items[0].Token) {
		t.Fatalf("re-init must not reprint existing tokens")
	}
}

func TestProdInitPersistsSetOverrides(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prod")
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetContext(t.Context())

	if err := runProdInit(cmd, dir, []string{"server.http.addr=:9090"}); err != nil {
		t.Fatalf("runProdInit: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(raw), "addr: :9090") {
		t.Fatalf("expected persisted listen addr :9090, got:\n%s", raw)
	}
}

func TestProdInitPreservesExistingPluginSettingsOnSet(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prod")
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetContext(t.Context())
	if err := runProdInit(cmd, dir, nil); err != nil {
		t.Fatalf("runProdInit: %v", err)
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	if err := runProdInit(cmd, dir, []string{"plugins.auth.enabled=false"}); err != nil {
		t.Fatalf("disable auth plugin: %v", err)
	}
	if err := runProdInit(cmd, dir, []string{"server.http.addr=:9090"}); err != nil {
		t.Fatalf("re-init with --set: %v", err)
	}
	got, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read rewritten config: %v", err)
	}
	text := string(got)
	if !strings.Contains(text, "enabled: false") {
		t.Fatalf("expected disabled auth plugin to be preserved, got:\n%s", text)
	}
	if !strings.Contains(text, "addr: :9090") {
		t.Fatalf("expected persisted listen addr :9090, got:\n%s", text)
	}
	if !strings.Contains(text, filepath.ToSlash(filepath.Join(dir, "data", "auth.db"))) {
		t.Fatalf("expected auth db path to stay under workspace, got:\n%s", text)
	}
}

func TestProdInitPersistsEnvOverrides(t *testing.T) {
	t.Setenv("BOTGATE_SERVER__HTTP__ADDR", ":9191")
	dir := filepath.Join(t.TempDir(), "prod")
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetContext(t.Context())

	if err := runProdInit(cmd, dir, nil); err != nil {
		t.Fatalf("runProdInit: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(raw), "addr: :9191") {
		t.Fatalf("expected persisted env listen addr :9191, got:\n%s", raw)
	}
}

func TestProdInitSeedsMissingDefaultIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prod")
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetContext(t.Context())
	if err := runProdInit(cmd, dir, nil); err != nil {
		t.Fatalf("runProdInit: %v", err)
	}

	svc := authsvc.New(filepath.Join(dir, "data", "auth.db"))
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := svc.GetByID(t.Context(), "bot"); err != nil {
		t.Fatalf("expected bot identity: %v", err)
	}
	// Remove bot to simulate a crash after admin was written.
	admin, err := svc.GetByID(t.Context(), "admin")
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	if err := deleteIdentity(t, svc, "bot"); err != nil {
		t.Fatalf("delete bot: %v", err)
	}

	var out2 bytes.Buffer
	cmd.SetOut(&out2)
	if err := runProdInit(cmd, dir, nil); err != nil {
		t.Fatalf("recovery init: %v", err)
	}
	bot, err := svc.GetByID(t.Context(), "bot")
	if err != nil || bot.Token == "" {
		t.Fatalf("expected missing bot identity to be reseeded, got %#v err=%v", bot, err)
	}
	if strings.Contains(out2.String(), admin.Token) {
		t.Fatalf("recovery init must not reprint admin token")
	}
	if !strings.Contains(out2.String(), bot.Token) {
		t.Fatalf("recovery init should print the newly issued bot token")
	}
}

func TestIdentityListStatusDistinguishesExternalAndRevoked(t *testing.T) {
	status, _ := identityListStatus(&authsvc.Identity{ID: "sso-user", Source: "oidc"})
	if status != "external" {
		t.Fatalf("federated identity status=%q, want external", status)
	}
	status, _ = identityListStatus(&authsvc.Identity{ID: "admin", Source: "local"})
	if status != "revoked" {
		t.Fatalf("local identity without token status=%q, want revoked", status)
	}
	status, redacted := identityListStatus(&authsvc.Identity{ID: "bot", Source: "local", Token: "bg_abcdef123456"})
	if status != "active" || redacted == "bg_abcdef123456" {
		t.Fatalf("active local identity status=%q token=%q", status, redacted)
	}
}

func TestValidateCommandRejectsMissingGuard(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	pipes := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipes, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "engine:\n  db_path: " + filepath.ToSlash(filepath.Join(dir, "botgate.db")) +
		"\n  workflows_db_path: " + filepath.ToSlash(filepath.Join(dir, "workflows.db")) +
		"\n  pipelines_dir: " + filepath.ToSlash(pipes) + "\n"
	if err := os.WriteFile(cfg, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	star := `pipeline(name = "naked", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`
	if err := os.WriteFile(filepath.Join(pipes, "naked.star"), []byte(star), 0o644); err != nil {
		t.Fatal(err)
	}

	root := newRootCmd(nil)
	root.SetArgs([]string{"validate", "-c", cfg})
	err := root.Execute()
	if err == nil {
		t.Fatal("expected validate to fail")
	}
	if !strings.Contains(err.Error(), "naked") || !strings.Contains(err.Error(), "env.auth.verify") {
		t.Fatalf("expected Chinese guard error, got %v", err)
	}
}
