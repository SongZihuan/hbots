package main

import (
	"bytes"
	"strings"
	"testing"
)

func execute(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return executeIn(t, "", args...)
}

func executeIn(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd(nil)
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	if stdin != "" {
		cmd.SetIn(strings.NewReader(stdin))
	}
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestHelp(t *testing.T) {
	out, err := execute(t, "--help")
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	for _, want := range []string{"hbots", "version", "init", "token", "serve", "server", "user", "secret", "pipeline", "validate", "client", "tui", "daemon", "demo", "help"} {
		if !strings.Contains(out, want) {
			t.Errorf("--help output missing %q:\n%s", want, out)
		}
	}
}

func TestDemoHelp(t *testing.T) {
	out, err := execute(t, "demo", "--help")
	if err != nil {
		t.Fatalf("demo --help: %v", err)
	}
	for _, want := range []string{"demo", "server", "client"} {
		if !strings.Contains(out, want) {
			t.Errorf("demo --help output missing %q:\n%s", want, out)
		}
	}
}

func TestVersionCommand(t *testing.T) {
	out, err := execute(t, "version")
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if got := strings.TrimSpace(out); got != version {
		t.Errorf("version = %q, want %q", got, version)
	}
}

func TestVersionFlag(t *testing.T) {
	out, err := execute(t, "--version")
	if err != nil {
		t.Fatalf("--version: %v", err)
	}
	if !strings.Contains(out, version) {
		t.Errorf("--version output missing %q:\n%s", version, out)
	}
}

func TestUnknownCommand(t *testing.T) {
	_, err := execute(t, "not-a-command")
	if err == nil {
		t.Fatal("expected error for unknown command")
	}
}

func TestTUIHelp(t *testing.T) {
	out, err := execute(t, "tui", "--help")
	if err != nil {
		t.Fatalf("tui --help: %v", err)
	}
	for _, want := range []string{"tui", "--config", "--gateway-url"} {
		if !strings.Contains(out, want) {
			t.Errorf("tui --help output missing %q:\n%s", want, out)
		}
	}
}
