package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
)

type syncStubNotifier struct {
	mu    sync.Mutex
	calls [][2]string
}

func (s *syncStubNotifier) Notify(_ context.Context, title, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, [2]string{title, body})
	return nil
}

func (s *syncStubNotifier) snapshot() [][2]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][2]string(nil), s.calls...)
}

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

func TestClientDaemonLifecycleAndJSONEnvelopes(t *testing.T) {
	clearClientEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Header.Get("Authorization") != "Bearer "+testClientToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{
				"messages": []map[string]any{{
					"seq":     1,
					"kind":    "notice",
					"payload": map[string]any{"title": "部署提醒", "body": "构建完成"},
					"read":    false,
				}},
			},
		})
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, ".hbots", "config.yaml")
	if err := config.Save(cfgPath, config.Config{GatewayURL: srv.URL, AccessToken: testClientToken}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	sock := testSocketPath(t)
	statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")

	// Status before start reports stopped with ExitOK.
	stOut, err := execute(t, "client", "daemon", "status", "--socket", sock, "--state-file", statePath, "--json")
	mustExitCode(t, err, ExitOK)
	stEnv := decodeEnvelope(t, stOut)
	var stData daemon.ServiceStatus
	if err := json.Unmarshal(stEnv.Data, &stData); err != nil || stData.State != "stopped" || stData.OK {
		t.Fatalf("unexpected stopped status: %+v err=%v", stData, err)
	}

	stub := &syncStubNotifier{}
	orig := newClientDaemonNotifier
	newClientDaemonNotifier = func() daemon.Notifier { return stub }
	t.Cleanup(func() { newClientDaemonNotifier = orig })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	var daemonOut strings.Builder
	root.SetOut(&daemonOut)
	root.SetErr(&daemonOut)
	root.SetArgs([]string{
		"client", "daemon", "start", "--foreground",
		"--config", cfgPath, "--socket", sock, "--state-file", statePath,
		"--interval", "25ms",
	})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		out, err := execute(t, "client", "daemon", "status", "--socket", sock, "--state-file", statePath, "--json")
		if err == nil {
			env := decodeEnvelope(t, out)
			var st daemon.ServiceStatus
			if json.Unmarshal(env.Data, &st) == nil && st.State == "running" && st.Cursor == 1 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify running status (both JSON and text) and flag ordering (`client --json daemon status`).
	runOut, err := execute(t, "client", "--json", "daemon", "status", "--socket", sock, "--state-file", statePath)
	mustExitCode(t, err, ExitOK)
	runEnv := decodeEnvelope(t, runOut)
	if err := json.Unmarshal(runEnv.Data, &stData); err != nil || !stData.OK || stData.State != "running" || stData.Cursor != 1 || stData.PID == 0 {
		t.Fatalf("unexpected running status: %+v err=%v", stData, err)
	}
	textStatus, err := execute(t, "client", "daemon", "status", "--socket", sock, "--state-file", statePath)
	mustExitCode(t, err, ExitOK)
	if !strings.Contains(textStatus, "运行中") || !strings.Contains(textStatus, "cursor=1") {
		t.Fatalf("unexpected text status: %q", textStatus)
	}

	// Duplicate start rejected with already_running.
	dupOut, err := execute(t, "client", "daemon", "start", "--foreground", "--config", cfgPath, "--socket", sock, "--state-file", statePath, "--json")
	mustExitCode(t, err, ExitError)
	dupEnv := decodeEnvelope(t, dupOut)
	if dupEnv.OK || dupEnv.Error == nil || dupEnv.Error.Code != "already_running" {
		t.Fatalf("unexpected duplicate start envelope: %+v", dupEnv)
	}

	// Test notification through running daemon.
	testOut, err := execute(t, "client", "daemon", "test", "--socket", sock, "--title", "CLI 测试", "--body", "你好桌面", "--json")
	mustExitCode(t, err, ExitOK)
	testEnv := decodeEnvelope(t, testOut)
	if !testEnv.OK || testEnv.Command != "daemon test" {
		t.Fatalf("unexpected test envelope: %+v", testEnv)
	}
	calls := stub.snapshot()
	if len(calls) != 2 || calls[1][0] != "CLI 测试" || calls[1][1] != "你好桌面" {
		t.Fatalf("unexpected notifier calls: %+v", calls)
	}

	// Stop daemon via CLI and confirm exit + socket cleanup.
	stopOut, err := execute(t, "client", "daemon", "stop", "--socket", sock, "--json")
	mustExitCode(t, err, ExitOK)
	stopEnv := decodeEnvelope(t, stopOut)
	if !stopEnv.OK || stopEnv.Command != "daemon stop" {
		t.Fatalf("unexpected stop envelope: %+v", stopEnv)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("foreground daemon start returned error: %v\n%s", err, daemonOut.String())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("foreground daemon did not exit after stop")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("daemon.sock still exists after stop: %v", err)
	}
}

func TestClientDaemonInstallCommand(t *testing.T) {
	clearClientEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	origRunner := daemonAutostartRunner
	daemonAutostartRunner = func(_ context.Context, _ string, _ ...string) error { return nil }
	t.Cleanup(func() { daemonAutostartRunner = origRunner })

	out, err := execute(t, "client", "daemon", "install", "--interval", "20s", "--json")
	mustExitCode(t, err, ExitOK)
	env := decodeEnvelope(t, out)
	if !env.OK || env.Command != "daemon install" {
		t.Fatalf("unexpected install envelope: %+v", env)
	}
	var res daemon.AutostartResult
	if err := json.Unmarshal(env.Data, &res); err != nil {
		t.Fatalf("decode install result: %v", err)
	}
	if res.OS != runtime.GOOS || res.Path == "" {
		t.Fatalf("unexpected install result: %+v", res)
	}
	raw, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatalf("read installed autostart file %s: %v", res.Path, err)
	}
	if !strings.Contains(string(raw), "--interval") || !strings.Contains(string(raw), "20s") {
		t.Fatalf("installed config missing interval 20s:\n%s", raw)
	}
}
