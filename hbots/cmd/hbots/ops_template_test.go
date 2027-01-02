package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	opsconfig "github.com/SongZihuan/hbots/hbots/internal/ops/config"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
)

func TestOpsPipelineTemplateListAndExportOffline(t *testing.T) {
	t.Setenv("HBOTS_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	// list works offline without pairing or server.
	listOut, err := execute(t, "ops", "pipeline", "template", "list")
	if err != nil {
		t.Fatalf("template list: %v\n%s", err, listOut)
	}
	for _, want := range []string{"name=github-pr-triage", "files=", "secrets=github_token", "description="} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("template list missing %q:\n%s", want, listOut)
		}
	}

	// Unknown template lists available templates.
	if _, err := execute(t, "ops", "pipeline", "template", "export", "no-such-template"); err == nil || !strings.Contains(err.Error(), "github-pr-triage") {
		t.Fatalf("unknown template export err = %v", err)
	}

	// Default target dir ./<template-name>.
	workDir := t.TempDir()
	t.Chdir(workDir)
	expDefaultOut, err := execute(t, "ops", "pipeline", "template", "export", "github-pr-triage")
	if err != nil {
		t.Fatalf("template export default dir: %v\n%s", err, expDefaultOut)
	}
	for _, want := range []string{"hbots ops pipeline push", "github_token", "hbots ops secret set"} {
		if !strings.Contains(expDefaultOut, want) {
			t.Fatalf("template export output missing %q:\n%s", want, expDefaultOut)
		}
	}
	defaultDir := filepath.Join(workDir, "github-pr-triage")
	if _, err := os.Stat(filepath.Join(defaultDir, "auth.me.star")); err != nil {
		t.Fatalf("missing exported auth.me.star: %v", err)
	}
	if _, err := os.Stat(filepath.Join(defaultDir, "opsconfig.yaml")); !os.IsNotExist(err) {
		t.Fatalf("opsconfig.yaml must not be exported: %v", err)
	}

	// Explicit target dir: Fail-Closed conflict check writes nothing and preserves existing file.
	customDir := filepath.Join(t.TempDir(), "tpl")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("# existing\n")
	conflictPath := filepath.Join(customDir, "auth.me.star")
	if err := os.WriteFile(conflictPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, "ops", "pipeline", "template", "export", "github-pr-triage", customDir); err == nil || !strings.Contains(err.Error(), "auth.me.star") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	if raw, err := os.ReadFile(conflictPath); err != nil || !bytes.Equal(raw, sentinel) {
		t.Fatalf("conflict file was altered: err=%v raw=%q", err, raw)
	}
	entries, err := os.ReadDir(customDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected only original file after conflict rejection, got %d entries (err=%v)", len(entries), err)
	}

	// --force overwrites existing files.
	if out, err := execute(t, "ops", "pipeline", "template", "export", "github-pr-triage", customDir, "--force"); err != nil {
		t.Fatalf("template export --force: %v\n%s", err, out)
	}
	after, err := os.ReadFile(conflictPath)
	if err != nil || bytes.Equal(after, sentinel) {
		t.Fatalf("expected conflict file to be overwritten by --force, err=%v", err)
	}
}

func TestOpsPipelinePushMultiFileAndCompatibility(t *testing.T) {
	srv := startRemoteOpsServer(t, true)
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	cfgPath := filepath.Join(t.TempDir(), ".hbots", "opsconfig.yaml")
	issued, err := srv.pair.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, issued.Code); err != nil {
		t.Fatalf("ops pair: %v\n%s", err, out)
	}
	loadedCfg, err := opsconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	makeStar := func(dir, name, ver string) string {
		t.Helper()
		src := `pipeline(name = "` + name + `", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {"ver": "` + ver + `"}
`
		p := filepath.Join(dir, name+".star")
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dir := t.TempDir()
	p1 := makeStar(dir, "batch.one", "b1")
	p2 := makeStar(dir, "batch.two", "b2")
	p3 := makeStar(dir, "batch.three", "b3")
	bad := filepath.Join(dir, "batch.bad.star")
	if err := os.WriteFile(bad, []byte("pipeline(name = \"batch.bad\", kind = \"query\")\ndef guard(:\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reject multi-file push combined with --name, --file, or explicit pipeline name.
	for _, badArgs := range [][]string{
		{"ops", "pipeline", "push", "--config", cfgPath, "--name", "custom", p1, p2},
		{"ops", "pipeline", "push", "--config", cfgPath, "--file", p1, p2, p3},
		{"ops", "pipeline", "push", "--config", cfgPath, "explicit.name", p1, p2},
		{"ops", "pipeline", "push", "--config", cfgPath, p1, "not_a_star"},
	} {
		if _, err := execute(t, badArgs...); err == nil {
			t.Fatalf("expected error for args %v", badArgs)
		}
	}

	// Push 2 files at once.
	out2, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, p1, p2)
	if err != nil {
		t.Fatalf("multi push 2 files: %v\n%s", err, out2)
	}
	if !strings.Contains(out2, "batch.one") || !strings.Contains(out2, "batch.two") || !strings.Contains(out2, "共推送 2 条流水线") {
		t.Fatalf("unexpected 2-file push output:\n%s", out2)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "batch.one", map[string]any{}); !strings.Contains(body, `"b1"`) {
		t.Fatalf("batch.one query = %s", body)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "batch.two", map[string]any{}); !strings.Contains(body, `"b2"`) {
		t.Fatalf("batch.two query = %s", body)
	}

	// Partial failure reports succeeded, failed, and remaining count.
	pOk := makeStar(dir, "partial.ok", "ok1")
	pSkip := makeStar(dir, "partial.skip", "skip1")
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, pOk, bad, pSkip); err == nil {
		t.Fatal("expected partial failure error")
	} else {
		for _, want := range []string{"partial.ok", "batch.bad", "已成功 1 个", "剩余 1 个未推送"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("partial failure err missing %q:\n%v", want, err)
			}
		}
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "partial.ok", map[string]any{}); !strings.Contains(body, `"ok1"`) {
		t.Fatalf("partial.ok should be loaded: %s", body)
	}
	if _, err := execute(t, "ops", "pipeline", "get", "--config", cfgPath, "partial.skip"); err == nil {
		t.Fatalf("partial.skip should not have been pushed after earlier failure")
	}

	// Push 3 valid files at once.
	out3, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, p1, p2, p3)
	if err != nil || !strings.Contains(out3, "共推送 3 条流水线") {
		t.Fatalf("multi push 3 files: err=%v out=%s", err, out3)
	}

	// Single-file compatibility: --name + -f, positional name + file, single .star, stdin.
	pSingle := makeStar(dir, "single.compat", "s1")
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, "--name", "single.compat", "-f", pSingle); err != nil {
		t.Fatalf("push --name -f: %v", err)
	}
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, "single.compat", pSingle); err != nil {
		t.Fatalf("push name file: %v", err)
	}
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, pSingle); err != nil {
		t.Fatalf("push single .star: %v", err)
	}
	stdinSrc, err := os.ReadFile(pSingle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := executeIn(t, string(stdinSrc), "ops", "pipeline", "push", "--config", cfgPath, "--name", "single.compat"); err != nil {
		t.Fatalf("push stdin: %v", err)
	}
}
