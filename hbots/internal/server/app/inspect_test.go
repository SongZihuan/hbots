package app_test

import (
	"os"
	"path/filepath"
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
