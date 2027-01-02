package main_test

import (
	"strings"
	"testing"
)

func TestUpdateRejectsRCAndVersionTogether(t *testing.T) {
	_, err := execute(t, "update", "--rc", "--version", "v0.4.1")
	if err == nil {
		t.Fatal("expected --rc and --version to conflict")
	}
	if !strings.Contains(err.Error(), "--rc") {
		t.Fatalf("conflict error = %v", err)
	}
}

func TestUpdateHelpAndRootListing(t *testing.T) {
	out, err := execute(t, "update", "--help")
	if err != nil {
		t.Fatalf("update --help: %v", err)
	}
	for _, want := range []string{"--check", "--rc", "--version", "--restart", "--home", "--socket", "--state-file"} {
		if !strings.Contains(out, want) {
			t.Errorf("update --help missing %q:\n%s", want, out)
		}
	}
	root, err := execute(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(root, "update") {
		t.Fatalf("root help missing update:\n%s", root)
	}
}
