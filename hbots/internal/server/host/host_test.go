package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/localipc"
)

func TestDefaultHomeAndOverride(t *testing.T) {
	got, err := ResolveHome("")
	if err != nil {
		t.Fatal(err)
	}
	want, err := DefaultHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("ResolveHome(\"\") = %q, want %q", got, want)
	}
	if !strings.HasSuffix(filepath.ToSlash(got), "/.hbots/server") {
		t.Fatalf("default home = %q, want suffix /.hbots/server", got)
	}

	override := filepath.Join(t.TempDir(), "custom-home")
	got, err = ResolveHome(override)
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(override)
	if err != nil {
		t.Fatal(err)
	}
	if got != abs {
		t.Fatalf("ResolveHome(override) = %q, want %q", got, abs)
	}
}

func TestInitValidateAndConfig(t *testing.T) {
	home := t.TempDir()
	if err := Init(home); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config.yaml")); err != nil {
		t.Fatalf("config.yaml: %v", err)
	}
	if err := Validate(home, ""); err != nil {
		t.Fatalf("validate: %v", err)
	}
	sum, err := ConfigSummary(home, "")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if sum.Workspace == "" || sum.Addr == "" || sum.PipelinesDir == "" {
		t.Fatalf("incomplete config summary: %+v", sum)
	}
	if err := Init(home); err != nil {
		t.Fatalf("second init should be idempotent: %v", err)
	}
}

func TestControlSocketStatusStopAndStaleCleanup(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, home, "") }()

	st := waitRunning(t, home)
	if st.State != "running" || st.PID == 0 || st.Home != home || st.StartedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	if _, err := os.Stat(SocketPath(home)); err != nil {
		t.Fatalf("control.sock: %v", err)
	}

	if err := Run(context.Background(), home, ""); !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("second run err = %v, want ErrAlreadyRunning", err)
	}

	if err := Halt(context.Background(), home); err != nil {
		t.Fatalf("halt: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("server did not stop after /stop")
	}
	if _, err := os.Stat(SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present: %v", err)
	}

	if err := os.WriteFile(SocketPath(home), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- Run(ctx2, home, "") }()
	waitRunning(t, home)
	cancel2()
	select {
	case err := <-errCh2:
		if err != nil {
			t.Fatalf("restart after stale socket: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("restarted server did not stop")
	}
}

func TestProbeStoppedWhenSocketMissing(t *testing.T) {
	home := t.TempDir()
	st, err := Probe(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "stopped" || st.OK {
		t.Fatalf("status = %+v", st)
	}
}

func startHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := Init(home); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func waitRunning(t *testing.T, home string) Status {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		st, err := Probe(context.Background(), home)
		if err == nil && st.State == "running" {
			return st
		}
		last = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("server not running: %v", last)
	return Status{}
}

func TestStatusJSONShape(t *testing.T) {
	raw, err := json.Marshal(Status{OK: true, State: "running", PID: 7, Home: "/tmp/h"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"ok"`, `"state"`, `"pid"`, `"home"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("status json missing %s: %s", key, raw)
		}
	}
}
