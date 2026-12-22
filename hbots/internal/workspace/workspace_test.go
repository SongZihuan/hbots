package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestInitWritesTemplateAndValidatePasses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	cfgPath, err := Init(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"config.yaml", "pipelines/auth.me.star", "pipelines/pipeline.list.star"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	if err := Validate(dir); err != nil {
		t.Fatalf("validate: %v", err)
	}
	cfg, err := LoadWorkspaceConfig(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.PluginSpecOf("auth").Config["db_path"].(string)
	want := filepath.Join(dir, "data", "auth.db")
	if got != want {
		t.Fatalf("auth db_path = %q, want %q", got, want)
	}
}

func TestAbsFromConfigKeepsMemorySentinel(t *testing.T) {
	if got := AbsFromConfig("config.yaml", ":memory:"); got != ":memory:" {
		t.Fatalf("expected :memory: to stay unchanged, got %q", got)
	}
}

func TestValidateIgnoresBotgateEnvOverrides(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_ENGINE__PIPELINES_DIR", filepath.Join(dir, "missing-pipelines"))
	if err := Validate(dir); err != nil {
		t.Fatalf("validate should read config.yaml only: %v", err)
	}
}

func TestLoadConfigRejectsInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("engine: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(cfg, nil); err == nil {
		t.Fatal("expected invalid yaml to fail")
	}
}
