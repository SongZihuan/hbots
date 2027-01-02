package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

func TestListPipelinesReadsPositionalDeclaration(t *testing.T) {
	dir := t.TempDir()
	src := "NAME = \"echo\"\npipeline(NAME, \"query\")\ndef guard(ctx, inputs, env):\n    return True\ndef run(ctx, inputs, env):\n    return {}\n"
	if err := os.WriteFile(filepath.Join(dir, "echo.star"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	items, err := app.ListPipelines(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Name != "echo" || items[0].Kind != "query" {
		t.Fatalf("ListPipelines = %#v", items)
	}
}

func TestListPipelinesKeepsCommandKind(t *testing.T) {
	dir := t.TempDir()
	src := "pipeline(name = \"act\", kind = \"command\", mode = \"sync\")\ndef guard(ctx, inputs, env):\n    return True\ndef run(ctx, inputs, env):\n    return {}\n"
	if err := os.WriteFile(filepath.Join(dir, "act.star"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	items, err := app.ListPipelines(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Name != "act" || items[0].Kind != "command" {
		t.Fatalf("ListPipelines = %#v", items)
	}
}

func TestCheckValidatesPipelineDir(t *testing.T) {
	setupConfig := func(t *testing.T) (string, string) {
		t.Helper()
		dir := t.TempDir()
		writeKeys(t, dir)
		cfgPath := filepath.Join(dir, "config.yaml")
		body := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\n"
		if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return cfgPath, filepath.Join(dir, "pipelines")
	}

	validPipe := `pipeline(name = "echo", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`

	t.Run("valid pipeline dir", func(t *testing.T) {
		cfgPath, pipesDir := setupConfig(t)
		if err := os.MkdirAll(pipesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pipesDir, "echo.star"), []byte(validPipe), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := app.Check(cfgPath); err != nil {
			t.Fatalf("Check valid dir: %v", err)
		}
	})

	t.Run("missing pipeline dir", func(t *testing.T) {
		cfgPath, _ := setupConfig(t)
		if err := app.Check(cfgPath); err == nil {
			t.Fatal("expected Check to fail when pipelines dir is missing")
		}
	})

	t.Run("syntax error", func(t *testing.T) {
		cfgPath, pipesDir := setupConfig(t)
		if err := os.MkdirAll(pipesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pipesDir, "broken.star"), []byte("def broken(\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := app.Check(cfgPath); err == nil {
			t.Fatal("expected Check to fail on syntax error")
		}
	})

	t.Run("invalid declaration", func(t *testing.T) {
		cfgPath, pipesDir := setupConfig(t)
		if err := os.MkdirAll(pipesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		invalidDecl := `pipeline(name = "bad-cmd", kind = "command")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`
		if err := os.WriteFile(filepath.Join(pipesDir, "bad.star"), []byte(invalidDecl), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := app.Check(cfgPath); err == nil {
			t.Fatal("expected Check to fail on invalid pipeline declaration")
		}
	})

	t.Run("duplicate pipeline", func(t *testing.T) {
		cfgPath, pipesDir := setupConfig(t)
		if err := os.MkdirAll(pipesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pipesDir, "a.star"), []byte(validPipe), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pipesDir, "b.star"), []byte(validPipe), 0o644); err != nil {
			t.Fatal(err)
		}
		err := app.Check(cfgPath)
		if err == nil || !strings.Contains(err.Error(), "duplicate pipeline") {
			t.Fatalf("expected Check duplicate pipeline error, got %v", err)
		}
	})
}
