package demo_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/demo"
)

func TestInitSandboxAndIdempotency(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "sandbox")

	summary, err := demo.Init(ctx, dir, nil)
	if err != nil {
		t.Fatalf("demo.Init failed: %v", err)
	}
	if !summary.ConfigCreated {
		t.Fatalf("expected config.yaml to be newly created")
	}
	if summary.PipelinesWritten != 25 {
		t.Fatalf("expected 25 embedded pipelines written, got %d", summary.PipelinesWritten)
	}

	for _, p := range []string{
		summary.Layout.ConfigPath,
		summary.DBPath,
		summary.AuthDBPath,
		filepath.Join(summary.PipelinesDir, "auth.me.star"),
		filepath.Join(summary.PipelinesDir, "pipeline.list.star"),
		filepath.Join(summary.PipelinesDir, "send-notice.star"),
		filepath.Join(summary.PipelinesDir, "webhook.emit.star"),
		filepath.Join(summary.PipelinesDir, "githubflow.pr.star"),
		filepath.Join(summary.PipelinesDir, "githubflow.ci.star"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s to exist: %v", p, err)
		}
	}
	for _, name := range []string{"githubflow.pr.star", "githubflow.ci.star"} {
		raw, err := os.ReadFile(filepath.Join(summary.PipelinesDir, name))
		if err != nil {
			t.Fatalf("read demo %s: %v", name, err)
		}
		if !strings.Contains(string(raw), `token = ctx.secret("env", "GITHUB_TOKEN")`) {
			t.Fatalf("demo %s must pass GITHUB_TOKEN as SecretRef, got:\n%s", name, raw)
		}
	}

	// Local edits to a pipeline must be preserved on re-init.
	customFile := filepath.Join(summary.PipelinesDir, "quick-echo.star")
	if err := os.WriteFile(customFile, []byte("# custom"), 0o644); err != nil {
		t.Fatalf("write custom file: %v", err)
	}

	summary2, err := demo.Init(ctx, dir, nil)
	if err != nil {
		t.Fatalf("second demo.Init failed: %v", err)
	}
	if summary2.ConfigCreated {
		t.Fatalf("expected existing config.yaml to be preserved")
	}
	if summary2.PipelinesWritten != 0 {
		t.Fatalf("expected 0 pipelines rewritten on idempotent init, got %d", summary2.PipelinesWritten)
	}
	got, err := os.ReadFile(customFile)
	if err != nil || string(got) != "# custom" {
		t.Fatalf("expected custom pipeline edit to be preserved, got %q err=%v", string(got), err)
	}
}

func TestResolveToken(t *testing.T) {
	tok, err := demo.ResolveToken("bot", "")
	if err != nil || tok != demo.DemoBotToken {
		t.Fatalf("expected bot token, got %q err=%v", tok, err)
	}
	tok, err = demo.ResolveToken("human", "")
	if err != nil || tok != demo.DemoHumanToken {
		t.Fatalf("expected human token, got %q err=%v", tok, err)
	}
	tok, err = demo.ResolveToken("bot", "explicit_tok")
	if err != nil || tok != "explicit_tok" {
		t.Fatalf("expected explicit token precedence, got %q err=%v", tok, err)
	}
	if _, err := demo.ResolveToken("unknown", ""); err == nil {
		t.Fatalf("expected error for unknown demo actor")
	}
}
