package main_test

import (
	"strings"
	"testing"
)

func TestBareHbotsNonTTYPrintsHelp(t *testing.T) {
	for _, loggedIn := range []bool{false, true} {
		t.Run(map[bool]string{false: "logged_out", true: "logged_in"}[loggedIn], func(t *testing.T) {
			clearClientEnv(t)
			if loggedIn {
				t.Setenv("HBOTS_URL", "http://127.0.0.1:8080")
				t.Setenv("HBOTS_TOKEN", testClientToken)
			}
			out, err := execute(t)
			mustExitCode(t, err, ExitOK)
			if !strings.Contains(out, "Usage:") || !strings.Contains(out, "hbots") {
				t.Fatalf("expected help output in a non-interactive terminal:\n%s", out)
			}
		})
	}
}

func TestClientTUICmdValidationNonInteractive(t *testing.T) {
	clearClientEnv(t)

	// --help works in non-TTY without login.
	out, err := execute(t, "client", "tui", "--help")
	mustExitCode(t, err, ExitOK)
	for _, want := range []string{"tui", "--socket", "--state-file", "--pipeline", "--to", "--interval"} {
		if !strings.Contains(out, want) {
			t.Fatalf("client tui --help missing %q:\n%s", want, out)
		}
	}

	// Non-TTY returns ExitUsage with clear Chinese message.
	_, err = execute(t, "client", "tui")
	mustExitCode(t, err, ExitUsage)
	if !strings.Contains(err.Error(), "交互式终端") {
		t.Fatalf("unexpected non-TTY error: %v", err)
	}

	// Non-TTY with --json emits structured JSON envelope.
	out, err = execute(t, "client", "tui", "--json")
	mustExitCode(t, err, ExitUsage)
	env := decodeEnvelope(t, out)
	if env.OK || env.Command != "tui" || env.ExitCode != ExitUsage || env.Error == nil || env.Error.Code != "non_interactive" {
		t.Fatalf("unexpected non-TTY JSON envelope: %+v", env)
	}

	// Extra positional argument returns ExitUsage.
	_, err = execute(t, "client", "tui", "extra")
	mustExitCode(t, err, ExitUsage)

	// Invalid --interval returns ExitUsage.
	_, err = execute(t, "client", "tui", "--interval", "0s")
	mustExitCode(t, err, ExitUsage)
}
