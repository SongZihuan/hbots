package templates_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/templates"
)

func TestListAndGetMetadata(t *testing.T) {
	list := templates.List()
	if len(list) == 0 {
		t.Fatal("expected at least one built-in template")
	}
	// Mutating returned slice must not affect registry.
	list[0].RequiredSecrets[0] = "mutated"

	tpl, err := templates.Get("  github-pr-triage  ")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if tpl.Name != "github-pr-triage" || strings.TrimSpace(tpl.Description) == "" {
		t.Fatalf("unexpected template metadata: %+v", tpl)
	}
	if !slices.Equal(tpl.RequiredSecrets, []string{"github_token"}) {
		t.Fatalf("RequiredSecrets = %v, want [github_token]", tpl.RequiredSecrets)
	}

	_, err = templates.Get("nonexistent-tpl")
	if err == nil || !strings.Contains(err.Error(), "github-pr-triage") {
		t.Fatalf("expected unknown template error listing available templates, got: %v", err)
	}
}

func TestFilesMatchDiskAndExcludeConfig(t *testing.T) {
	tpl, err := templates.Get("github-pr-triage")
	if err != nil {
		t.Fatal(err)
	}
	files, err := tpl.Files()
	if err != nil {
		t.Fatalf("Files: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("expected embedded .star files")
	}

	diskDir := filepath.Join("github-pr-triage", "pipelines")
	entries, err := os.ReadDir(diskDir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", diskDir, err)
	}
	want := make(map[string][]byte)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".star") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(diskDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		want[e.Name()] = raw
	}
	if len(files) != len(want) {
		t.Fatalf("embedded file count = %d, disk .star count = %d", len(files), len(want))
	}
	for _, f := range files {
		if strings.EqualFold(f.Name, "config.yaml") {
			t.Fatalf("config.yaml must not be embedded")
		}
		if len(bytes.TrimSpace(f.Content)) == 0 {
			t.Fatalf("embedded file %s is empty", f.Name)
		}
		expected, ok := want[f.Name]
		if !ok {
			t.Fatalf("unexpected embedded file %s", f.Name)
		}
		if !bytes.Equal(f.Content, expected) {
			t.Fatalf("embedded file %s differs from disk source", f.Name)
		}
	}
}

func TestApprovalRequiredCarriesTicketActions(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("github-pr-triage", "pipelines", "github.pr.approval_merge.star"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`kind = "pr.triage.approval_required"`,
		`{"label": "通过", "pipeline": "ticket.approve", "params": {"id": ticket_id}}`,
		`{"label": "拒绝", "pipeline": "ticket.reject", "params": {"id": ticket_id}}`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("approval_merge.star missing %s", want)
		}
	}
}

func TestExportFailClosedAndForce(t *testing.T) {
	tpl, err := templates.Get("github-pr-triage")
	if err != nil {
		t.Fatal(err)
	}
	files, err := tpl.Files()
	if err != nil {
		t.Fatal(err)
	}

	// Fresh directory export succeeds.
	dest := filepath.Join(t.TempDir(), "out")
	written, err := tpl.Export(dest, false)
	if err != nil {
		t.Fatalf("Export fresh: %v", err)
	}
	if len(written) != len(files) {
		t.Fatalf("written = %d, want %d", len(written), len(files))
	}
	if _, err := os.Stat(filepath.Join(dest, "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("config.yaml should not be exported: %v", err)
	}

	// Conflict preflight rejects entire batch without modifying existing or writing new files.
	conflictDir := t.TempDir()
	sentinel := []byte("# keep me\n")
	conflictFile := filepath.Join(conflictDir, "auth.me.star")
	if err := os.WriteFile(conflictFile, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.Export(conflictDir, false); err == nil || !strings.Contains(err.Error(), "auth.me.star") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	if raw, err := os.ReadFile(conflictFile); err != nil || !bytes.Equal(raw, sentinel) {
		t.Fatalf("existing file was modified on conflict: err=%v content=%q", err, raw)
	}
	remaining, err := os.ReadDir(conflictDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 {
		t.Fatalf("expected no other files written on conflict, got %d entries", len(remaining))
	}

	// --force overwrites and exports all files.
	if _, err := tpl.Export(conflictDir, true); err != nil {
		t.Fatalf("Export --force: %v", err)
	}
	after, err := os.ReadFile(conflictFile)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(after, sentinel) {
		t.Fatalf("expected auth.me.star to be overwritten with --force")
	}

	// Target path is a file -> rejected even with force.
	regularFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.Export(regularFile, true); err == nil {
		t.Fatal("expected error when target path is a regular file")
	}

	// Target contains a directory with same name as a .star file -> rejected even with force.
	dirCollision := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirCollision, "auth.me.star"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.Export(dirCollision, true); err == nil {
		t.Fatal("expected error when target contains colliding directory")
	}
}
