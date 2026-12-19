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
