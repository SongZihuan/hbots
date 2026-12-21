package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitCommandRequiresRepoWhenNonInteractive(t *testing.T) {
	_, err := execute(t, "init", "--workspace", t.TempDir(), "--config", filepath.Join(t.TempDir(), "config.yaml"))
	if err == nil {
		t.Fatal("expected missing --repo to fail")
	}
}

func TestInitCommandFullFlow(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	cfg := filepath.Join(root, "client", "config.yaml")
	out, err := execute(t, "init", "--repo", "owner/name", "--workspace", workspace, "--config", cfg, "--url", "http://127.0.0.1:8080")
	if err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "pipelines", "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `owner = "owner"`) || !strings.Contains(string(raw), `name = "name"`) {
		t.Fatalf("pipeline not pinned:\n%s", raw)
	}
	if _, err := os.Stat(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestInitCommandSyncsLocalURLToWorkspaceListenAddr(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	cfg := filepath.Join(root, "client", "config.yaml")
	out, err := execute(t, "init", "--repo", "owner/name", "--workspace", workspace, "--config", cfg, "--url", "http://127.0.0.1:18787")
	if err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "addr: 127.0.0.1:18787") && !strings.Contains(string(raw), `addr: "127.0.0.1:18787"`) {
		t.Fatalf("workspace listen addr was not synced from --url:\n%s", raw)
	}
}
