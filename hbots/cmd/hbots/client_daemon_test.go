package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hbcd-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "daemon.sock")
}

func TestClientDaemonHelpAndValidation(t *testing.T) {
	clearClientEnv(t)

	out, err := execute(t, "client", "daemon", "--help")
	mustExitCode(t, err, ExitOK)
	for _, want := range []string{"start", "stop", "status", "test", "install", "--socket", "--state-file"} {
		if !strings.Contains(out, want) {
			t.Fatalf("client daemon --help missing %q:\n%s", want, out)
		}
	}

	// Unknown subcommand with --json returns ExitUsage JSON envelope.
	out, err = execute(t, "client", "daemon", "bogus", "--json")
	mustExitCode(t, err, ExitUsage)
	env := decodeEnvelope(t, out)
	if env.OK || env.Command != "daemon" || env.ExitCode != ExitUsage {
		t.Fatalf("unexpected unknown subcmd envelope: %+v", env)
	}

	// Invalid interval rejected.
	out, err = execute(t, "client", "daemon", "start", "--interval", "0s", "--json")
	mustExitCode(t, err, ExitUsage)
	env = decodeEnvelope(t, out)
	if env.OK || env.Command != "daemon start" || env.ExitCode != ExitUsage {
		t.Fatalf("unexpected invalid interval envelope: %+v", env)
	}

	// Unauthenticated start returns ExitAuth.
	out, err = execute(t, "client", "daemon", "start", "--url", "http://127.0.0.1:8080", "--json")
	mustExitCode(t, err, ExitAuth)
	env = decodeEnvelope(t, out)
	if env.OK || env.ExitCode != ExitAuth || env.Error == nil || env.Error.Code != "unauthenticated" {
		t.Fatalf("unexpected unauth start envelope: %+v", env)
	}

	// Stop and test when daemon not running return ExitUnreachable.
	sock := testSocketPath(t)
	out, err = execute(t, "client", "daemon", "stop", "--socket", sock, "--json")
	mustExitCode(t, err, ExitUnreachable)
	env = decodeEnvelope(t, out)
	if env.OK || env.Error == nil || env.Error.Code != "daemon_not_running" {
		t.Fatalf("unexpected stop-not-running envelope: %+v", env)
	}

	out, err = execute(t, "client", "daemon", "test", "--socket", sock, "--json")
	mustExitCode(t, err, ExitUnreachable)
	env = decodeEnvelope(t, out)
	if env.OK || env.Error == nil || env.Error.Code != "daemon_not_running" {
		t.Fatalf("unexpected test-not-running envelope: %+v", env)
	}
}
