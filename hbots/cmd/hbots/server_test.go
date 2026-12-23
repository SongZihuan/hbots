package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServerHelpListsLifecycleCommands(t *testing.T) {
	out, err := execute(t, "server", "--help")
	if err != nil {
		t.Fatalf("server --help: %v", err)
	}
	for _, want := range []string{"init", "start", "stop", "status", "validate", "config", "service", "--home"} {
		if !strings.Contains(out, want) {
			t.Errorf("server --help missing %q:\n%s", want, out)
		}
	}
}

func TestServerHomeDefaultAndOverride(t *testing.T) {
	home, err := resolveServerHome("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(home), "/.hbots/server") {
		t.Fatalf("default home = %q", home)
	}
	override := filepath.Join(t.TempDir(), "srv")
	got, err := resolveServerHome(override)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(override)
	if got != abs {
		t.Fatalf("override home = %q, want %q", got, abs)
	}
}

func TestServerInitValidateConfigAndForegroundLifecycle(t *testing.T) {
	home := t.TempDir()
	initOut, err := execute(t, "server", "init", "--home", home)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, initOut)
	}
	validated, err := execute(t, "server", "validate", "--home", home)
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, validated)
	}
	cfgView, err := execute(t, "server", "config", "--home", home)
	if err != nil {
		t.Fatalf("config: %v\n%s", err, cfgView)
	}
	if !strings.Contains(cfgView, "workspace=") || strings.Contains(cfgView, "master_key") {
		t.Fatalf("config output = %s", cfgView)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	buf := new(strings.Builder)
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs([]string{"server", "start", "--foreground", "--home", home})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	deadline := time.Now().Add(8 * time.Second)
	var status string
	for time.Now().Before(deadline) {
		status, err = execute(t, "server", "status", "--home", home)
		if err == nil && strings.Contains(status, `"state":"running"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(status, `"state":"running"`) || !strings.Contains(status, `"pid":`) {
		t.Fatalf("status = %s err=%v", status, err)
	}

	stopped, err := execute(t, "server", "stop", "--home", home)
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, stopped)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("foreground start: %v\n%s", err, buf.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatal("foreground server did not exit after stop")
	}
	if _, err := os.Stat(filepath.Join(home, "control.sock")); !os.IsNotExist(err) {
		t.Fatalf("control.sock still present: %v", err)
	}

	after, err := execute(t, "server", "status", "--home", home)
	if err != nil {
		t.Fatalf("status after stop: %v\n%s", err, after)
	}
	if !strings.Contains(after, `"state":"stopped"`) {
		t.Fatalf("status after stop = %s", after)
	}
}

func TestServerUnknownSubcommand(t *testing.T) {
	if _, err := execute(t, "server", "pair"); err == nil {
		t.Fatal("pair must not be implemented in this change")
	}
}

func TestServerDaemonInitStartStatusStop(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "hbots")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("server", "init", "--home", home)
	run("server", "start", "--home", home)
	status := run("server", "status", "--home", home)
	if !strings.Contains(status, `"state":"running"`) {
		t.Fatalf("status = %s", status)
	}
	if _, err := exec.Command(bin, "server", "start", "--home", home).CombinedOutput(); err == nil {
		t.Fatal("second start should be rejected")
	}
	run("server", "stop", "--home", home)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(home, "control.sock")); os.IsNotExist(err) {
			after := run("server", "status", "--home", home)
			if !strings.Contains(after, `"state":"stopped"`) {
				t.Fatalf("status after stop = %s", after)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("control.sock still present after daemon stop")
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
