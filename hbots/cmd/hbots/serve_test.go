package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

func TestValidatePassesInitializedWorkspace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "validate", "-c", dir)
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, out)
	}
	if !strings.Contains(out, "校验通过") {
		t.Fatalf("expected success message, got:\n%s", out)
	}
}

func TestValidateFailsWhenGuardOmitsAuthVerify(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	bad := `pipeline(name = "open-query", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	if err := os.WriteFile(filepath.Join(dir, "pipelines", "open-query.star"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "validate", "-c", filepath.Join(dir, "config.yaml"))
	if err == nil {
		t.Fatalf("expected non-zero validate failure, got:\n%s", out)
	}
	if !strings.Contains(out+err.Error(), "auth.verify") && !strings.Contains(out+err.Error(), "鉴权") {
		t.Fatalf("expected auth guard diagnostic, got err=%v out=%s", err, out)
	}
}

func TestServeRejectsMissingConfig(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-config.yaml")
	out, err := execute(t, "serve", "-c", missing)
	if err == nil {
		t.Fatalf("serve should reject missing config, got:\n%s", out)
	}
}

func TestServeValidateRejectsSetOverrides(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "serve", "-c", dir, "--validate", "--set", "engine.pipelines_dir=./other")
	if err == nil {
		t.Fatalf("serve --validate should reject --set, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "--set") {
		t.Fatalf("expected --set rejection, got %v", err)
	}
}

func TestServeValidateIgnoresCLIEnvAndRejectsConfigEnv(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_CLI_TOKEN", "cli-token-should-not-block-precheck")
	t.Setenv("BOTGATE_ENGINE__PIPELINES_DIR", filepath.Join(dir, "other-pipelines"))
	out, err := execute(t, "serve", "-c", dir, "--validate")
	if err == nil {
		t.Fatalf("serve --validate should reject BOTGATE_* config overrides, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "BOTGATE_") {
		t.Fatalf("expected config env rejection, got %v", err)
	}
}
