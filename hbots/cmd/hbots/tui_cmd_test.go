package main

import (
	"os"
	"strings"
	"testing"
)

func stubTerminals(t *testing.T, stdinTTY, stdoutTTY bool) {
	t.Helper()
	orig := isTerminal
	isTerminal = func(fd uintptr) bool {
		switch fd {
		case os.Stdin.Fd():
			return stdinTTY
		case os.Stdout.Fd():
			return stdoutTTY
		default:
			return orig(fd)
		}
	}
	t.Cleanup(func() { isTerminal = orig })
}

func assertInteractiveTTYError(t *testing.T, out string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error when stdin/stdout are not interactive terminals, got help output:\n%s", out)
	}
	msg := err.Error()
	if !strings.Contains(msg, "交互式终端") {
		t.Errorf("error should mention interactive terminal, got %q", msg)
	}
	if strings.Contains(out, "Usage:") {
		t.Errorf("non-TTY tui should not print help, got:\n%s", out)
	}
}

func TestTUINonTTYReturnsError(t *testing.T) {
	out, err := execute(t, "tui")
	assertInteractiveTTYError(t, out, err)
}

func TestTUIStdinNonTTYReturnsError(t *testing.T) {
	stubTerminals(t, false, true)
	out, err := execute(t, "tui")
	assertInteractiveTTYError(t, out, err)
}

func TestTUIStdoutNonTTYReturnsError(t *testing.T) {
	stubTerminals(t, true, false)
	out, err := execute(t, "tui")
	assertInteractiveTTYError(t, out, err)
}

func TestTUIHelpStillWorksWithoutTTY(t *testing.T) {
	out, err := execute(t, "tui", "--help")
	if err != nil {
		t.Fatalf("tui --help: %v", err)
	}
	for _, want := range []string{"tui", "--config", "--gateway-url", "Usage:"} {
		if !strings.Contains(out, want) {
			t.Errorf("tui --help output missing %q:\n%s", want, out)
		}
	}

	out, err = execute(t, "tui", "-h")
	if err != nil {
		t.Fatalf("tui -h: %v", err)
	}
	if !strings.Contains(out, "Usage:") {
		t.Errorf("tui -h output missing Usage:\n%s", out)
	}
}
