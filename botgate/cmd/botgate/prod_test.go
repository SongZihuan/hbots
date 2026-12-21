package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestHelpOmitsDemoAndTUI(t *testing.T) {
	out, err := runCLI(t, "--help")
	if err != nil {
		t.Fatalf("--help: %v\n%s", err, out)
	}
	for _, gone := range []string{"demo"} {
		if strings.Contains(out, gone) {
			t.Fatalf("botgate help should not expose %q:\n%s", gone, out)
		}
	}
	if _, err := runCLI(t, "demo"); err == nil {
		t.Fatal("botgate demo should be an unknown command")
	}
}

func TestInitCreatesCleanWorkspaceWithoutDemoSecrets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	out, err := runCLI(t, "init", "--dir", dir)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	for _, rel := range []string{"config.yaml", "pipelines/auth.me.star", "pipelines/pipeline.list.star"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(cfg) + out
	for _, secret := range []string{"bg_bot_7f3a9c", "bg_human_4e8d2b"} {
		if strings.Contains(body, secret) {
			t.Fatalf("init leaked demo seed %s", secret)
		}
	}
	if extractIssuedToken(t, out) == "" {
		t.Fatalf("init should print a one-time random token, got:\n%s", out)
	}
	if !strings.Contains(string(cfg), "adapter: local") {
		t.Fatalf("init workspace should default notify adapter to local:\n%s", cfg)
	}
}

func TestInitIsIdempotentAndDoesNotReprintToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	first, err := runCLI(t, "init", "--dir", dir)
	if err != nil {
		t.Fatalf("first init: %v\n%s", err, first)
	}
	second, err := runCLI(t, "init", "--dir", dir)
	if err != nil {
		t.Fatalf("second init: %v\n%s", err, second)
	}
	if strings.Contains(second, "bg_") {
		t.Fatalf("re-init must not reprint tokens:\n%s", second)
	}
}

func TestValidatePassesInitializedWorkspace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := runCLI(t, "init", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "validate", "-c", dir)
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, out)
	}
	if !strings.Contains(out, "校验通过") {
		t.Fatalf("expected success message, got:\n%s", out)
	}
}

func TestInitWorkspaceGitHubFlowQueryPipelinesPassToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := runCLI(t, "init", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"githubflow.pr.star", "githubflow.ci.star"} {
		raw, err := os.ReadFile(filepath.Join(dir, "pipelines", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(raw)
		if !strings.Contains(src, `token = ctx.secret("env", "GITHUB_TOKEN")`) {
			t.Fatalf("%s must pass GITHUB_TOKEN as SecretRef, got:\n%s", name, src)
		}
		if strings.Contains(src, "ghp_") || strings.Contains(src, "github_pat_") {
			t.Fatalf("%s must not embed a plaintext GitHub token", name)
		}
	}
}

func TestValidateFailsWhenGuardOmitsAuthVerify(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := runCLI(t, "init", "--dir", dir); err != nil {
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
	out, err := runCLI(t, "validate", "-c", filepath.Join(dir, "config.yaml"))
	if err == nil {
		t.Fatalf("expected non-zero validate failure, got:\n%s", out)
	}
	if !strings.Contains(out+err.Error(), "auth.verify") && !strings.Contains(out+err.Error(), "鉴权") {
		t.Fatalf("expected auth guard diagnostic, got err=%v out=%s", err, out)
	}
}

func TestTokenIssueListRevokeDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := runCLI(t, "init", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.yaml")

	issued, err := runCLI(t, "token", "issue", "-c", cfg, "--subject", "ops", "--scope", "human")
	if err != nil {
		t.Fatalf("issue: %v\n%s", err, issued)
	}
	plain := extractIssuedToken(t, issued)
	if !strings.HasPrefix(plain, "bg_") {
		t.Fatalf("unexpected token %q", plain)
	}

	listed, err := runCLI(t, "token", "list", "-c", cfg)
	if err != nil {
		t.Fatalf("list: %v\n%s", err, listed)
	}
	if strings.Contains(listed, plain) {
		t.Fatalf("list leaked plaintext token:\n%s", listed)
	}
	if !strings.Contains(listed, "ops") {
		t.Fatalf("list missing subject:\n%s", listed)
	}
	id := extractTokenID(t, listed, "ops")

	revoked, err := runCLI(t, "token", "revoke", "-c", cfg, "--id", id)
	if err != nil {
		t.Fatalf("revoke: %v\n%s", err, revoked)
	}
	listed, err = runCLI(t, "token", "list", "-c", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed, "revoked=true") && !strings.Contains(listed, "status=revoked") {
		t.Fatalf("expected revoked status:\n%s", listed)
	}

	deleted, err := runCLI(t, "token", "delete", "-c", cfg, "--id", id)
	if err != nil {
		t.Fatalf("delete: %v\n%s", err, deleted)
	}
	listed, err = runCLI(t, "token", "list", "-c", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listed, "subject=ops") || strings.Contains(listed, "id="+id) {
		t.Fatalf("deleted token still listed:\n%s", listed)
	}
}

func TestServeRejectsMissingConfig(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-config.yaml")
	out, err := runCLI(t, "serve", "-c", missing)
	if err == nil {
		t.Fatalf("serve should reject missing config, got:\n%s", out)
	}
	if strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("serve command missing: %v", err)
	}
}

func TestServeValidateIgnoresCLIEnvAndRejectsConfigEnv(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := runCLI(t, "init", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_CLI_TOKEN", "cli-token-should-not-block-precheck")
	t.Setenv("SERVER", ":8080")
	t.Setenv("ENGINE", "ignored")
	t.Setenv("engine.pipelines_dir", "./ignored")
	t.Setenv("BOTGATE_ENGINE__PIPELINES_DIR", filepath.Join(dir, "other-pipelines"))
	out, err := runCLI(t, "serve", "-c", dir, "--validate")
	if err == nil {
		t.Fatalf("serve --validate should reject BOTGATE_* config overrides, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "BOTGATE_") {
		t.Fatalf("expected config env rejection, got %v", err)
	}
	if err := os.Unsetenv("BOTGATE_ENGINE__PIPELINES_DIR"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_ENGINE.PIPELINES_DIR", filepath.Join(dir, "other-pipelines"))
	out, err = runCLI(t, "serve", "-c", dir, "--validate")
	if err == nil || !strings.Contains(err.Error(), "BOTGATE_") {
		t.Fatalf("dotted BOTGATE_ENGINE.PIPELINES_DIR should be rejected, err=%v out=%s", err, out)
	}
	if err := os.Unsetenv("BOTGATE_ENGINE.PIPELINES_DIR"); err != nil {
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
	out, err = runCLI(t, "serve", "-c", dir, "--validate")
	if err == nil {
		t.Fatalf("serve --validate should fail the auth guard, got:\n%s", out)
	}
	if strings.Contains(err.Error(), "BOTGATE_") {
		t.Fatalf("BOTGATE_CLI_TOKEN must not block precheck: %v", err)
	}
}

func TestServeValidateRejectsSetOverrides(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := runCLI(t, "init", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "serve", "-c", dir, "--validate", "--set", "engine.pipelines_dir=./other")
	if err == nil {
		t.Fatalf("serve --validate should reject --set, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "--set") {
		t.Fatalf("expected --set rejection, got %v", err)
	}
}

func TestAbsFromConfigKeepsMemorySentinel(t *testing.T) {
	if got := absFromConfig("config.yaml", ":memory:"); got != ":memory:" {
		t.Fatalf("expected :memory: to stay unchanged, got %q", got)
	}
}

func TestLoadWorkspaceConfigResolvesDefaultPluginDB(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	body := "engine:\n  db_path: ./data/botgate.db\n  workflows_db_path: ./data/workflows.db\n  pipelines_dir: ./pipelines\nplugins:\n  auth:\n    enabled: true\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadWorkspaceConfig(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.PluginSpecOf("auth").Config["db_path"].(string)
	want := filepath.Join(dir, "data", "auth.db")
	if got != want {
		t.Fatalf("auth db_path = %q, want %q", got, want)
	}
}

func TestServeRejectsInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("engine: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "serve", "-c", cfg)
	if err == nil {
		t.Fatalf("serve should reject invalid config, got:\n%s", out)
	}
	if strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("serve command missing: %v", err)
	}
}

func extractIssuedToken(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "bg_") {
			return line
		}
		if i := strings.Index(line, "token="); i >= 0 {
			return strings.TrimSpace(line[i+len("token="):])
		}
	}
	t.Fatalf("no token in output:\n%s", out)
	return ""
}

func extractTokenID(t *testing.T, listed, subject string) string {
	t.Helper()
	for _, line := range strings.Split(listed, "\n") {
		if !strings.Contains(line, "subject="+subject) && !strings.Contains(line, subject) {
			continue
		}
		for _, field := range strings.Fields(line) {
			if strings.HasPrefix(field, "id=") {
				return strings.TrimPrefix(field, "id=")
			}
		}
	}
	t.Fatalf("no id for subject %s in:\n%s", subject, listed)
	return ""
}
