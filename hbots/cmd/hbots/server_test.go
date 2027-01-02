package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

func TestServerHelpListsOnlyAlignedCommands(t *testing.T) {
	out, err := execute(t, "server", "--help")
	if err != nil {
		t.Fatalf("server --help: %v", err)
	}
	for _, want := range []string{"init", "start", "pair", "service", "--home"} {
		if !strings.Contains(out, want) {
			t.Errorf("server --help missing %q:\n%s", want, out)
		}
	}
	for _, removed := range []string{"\n  stop ", "\n  status ", "\n  validate ", "\n  config ", "\n  user ", "\n  token ", "\n  secret ", "\n  pair-admin "} {
		if strings.Contains(out, removed) {
			t.Errorf("server --help must not contain removed command %q:\n%s", strings.TrimSpace(removed), out)
		}
	}
}

func TestServerUnknownAndRemovedSubcommands(t *testing.T) {
	for _, sub := range []string{"nonexistent", "stop", "status", "validate", "config", "user", "token", "secret", "pair-admin"} {
		if _, err := execute(t, "server", sub); err == nil {
			t.Fatalf("subcommand %q should fail", sub)
		}
	}
}

func TestServerInitWithTemplateCLI(t *testing.T) {
	if _, err := execute(t, "server", "init", "--home", t.TempDir(), "--template", "   "); err == nil {
		t.Fatal("expected error for empty --template")
	}
	if _, err := execute(t, "server", "init", "--home", t.TempDir(), "--force"); err == nil {
		t.Fatal("expected error for --force without --template")
	}

	home := filepath.Join(t.TempDir(), "srv")
	out, err := execute(t, "server", "init", "--home", home, "--template", "github-pr-triage")
	if err != nil {
		t.Fatalf("server init --template: %v\n%s", err, out)
	}
	for _, want := range []string{"initialized " + home, "github-pr-triage", "github_token", "hbots ops secret set"} {
		if !strings.Contains(out, want) {
			t.Fatalf("server init --template output missing %q:\n%s", want, out)
		}
	}
	if err := app.Validate(home, ""); err != nil {
		t.Fatalf("app.Validate after init --template: %v", err)
	}
	if _, err := execute(t, "server", "init", "--home", home, "--template", "github-pr-triage"); err == nil {
		t.Fatal("expected duplicate init --template to fail without --force")
	}
	if _, err := execute(t, "server", "init", "--home", home, "--template", "github-pr-triage", "--force"); err != nil {
		t.Fatalf("server init --template --force: %v", err)
	}
}

func TestServerPairFlagValidation(t *testing.T) {
	if _, err := execute(t, "server", "pair", "--revoke-old"); err == nil || !strings.Contains(err.Error(), "--recover") {
		t.Fatalf("pair --revoke-old err = %v", err)
	}
	if _, err := execute(t, "server", "pair", "--recover", "   "); err == nil {
		t.Fatal("pair --recover empty should fail")
	}
}

func TestServerServiceInstallUninstall(t *testing.T) {
	if os.Getenv("HBOTS_TEST_SERVICE") == "" {
		t.Skip("set HBOTS_TEST_SERVICE=1 to exercise the real service manager")
	}
	home := t.TempDir()
	if _, err := execute(t, "server", "init", "--home", home); err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "server", "service", "install", "--home", home); err != nil {
		t.Skipf("service install not available: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = execute(t, "server", "service", "uninstall", "--home", home) })
	status, err := execute(t, "server", "service", "status", "--home", home)
	if err != nil {
		t.Fatalf("service status: %v\n%s", err, status)
	}
	if _, err := execute(t, "server", "service", "uninstall", "--home", home); err != nil {
		t.Fatalf("service uninstall: %v", err)
	}
}
