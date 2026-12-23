package app_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

func TestLooksLikeAssemblyAcceptsDefaultedConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !app.LooksLikeAssembly(path) {
		t.Fatal("empty assembly config should use the assembly checker")
	}
	legacy := filepath.Join(dir, "legacy.yaml")
	if err := os.WriteFile(legacy, []byte("engine:\n  pipelines_dir: ./pipelines\nplugins: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if app.LooksLikeAssembly(legacy) {
		t.Fatal("legacy engine/plugins config must keep the old checker")
	}
}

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
