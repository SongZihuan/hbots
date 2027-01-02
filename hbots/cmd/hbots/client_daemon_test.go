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

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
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
	cfgPath := filepath.Join(tmp, ".hbots", "client.yaml")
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
	newClientDaemonNotifier = func() clientapp.Notifier { return stub }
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

	// Non-default relative HBOTS_CONFIG must be converted to an absolute path and written to --config.
	workDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	relCfg := filepath.Join(".", "custom-env-config.yaml")
	wantAbsCfg, err := filepath.Abs(relCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HBOTS_CONFIG", relCfg)

	envOut, err := execute(t, "client", "daemon", "install", "--json")
	mustExitCode(t, err, ExitOK)
	envResp := decodeEnvelope(t, envOut)
	var envRes daemon.AutostartResult
	if err := json.Unmarshal(envResp.Data, &envRes); err != nil {
		t.Fatalf("decode env install result: %v", err)
	}
	envRaw, err := os.ReadFile(envRes.Path)
	if err != nil {
		t.Fatalf("read env installed autostart file: %v", err)
	}
	if !strings.Contains(string(envRaw), "--config") || !strings.Contains(string(envRaw), wantAbsCfg) {
		t.Fatalf("expected HBOTS_CONFIG absolute path %q in autostart config:\n%s", wantAbsCfg, envRaw)
	}

	// Default HBOTS_CONFIG (empty) should not emit --config.
	t.Setenv("HBOTS_CONFIG", "")
	defOut, err := execute(t, "client", "daemon", "install", "--json")
	mustExitCode(t, err, ExitOK)
	defResp := decodeEnvelope(t, defOut)
	var defRes daemon.AutostartResult
	if err := json.Unmarshal(defResp.Data, &defRes); err != nil {
		t.Fatalf("decode default install result: %v", err)
	}
	defRaw, err := os.ReadFile(defRes.Path)
	if err != nil {
		t.Fatalf("read default installed autostart file: %v", err)
	}
	if strings.Contains(string(defRaw), "--config") {
		t.Fatalf("default config install should not emit --config:\n%s", defRaw)
	}
}

func TestClientDaemonReloadsCredentialsOnLogoutAndLogin(t *testing.T) {
	clearClientEnv(t)

	const tok2 = "bg_user_secret_token_second"
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					"payload": map[string]any{"title": "用户A消息", "body": "from-srv1"},
					"read":    false,
				}},
			},
		})
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Header.Get("Authorization") != "Bearer "+tok2 {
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
					"payload": map[string]any{"title": "用户B消息", "body": "from-srv2"},
					"read":    false,
				}},
			},
		})
	}))
	defer srv2.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, ".hbots", "client.yaml")
	if err := config.Save(cfgPath, config.Config{GatewayURL: srv1.URL, AccessToken: testClientToken}); err != nil {
		t.Fatalf("save initial config: %v", err)
	}
	sock := testSocketPath(t)
	statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")

	stub := &syncStubNotifier{}
	orig := newClientDaemonNotifier
	newClientDaemonNotifier = func() clientapp.Notifier { return stub }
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

	waitStatus := func(desc string, pred func(daemon.ServiceStatus) bool) daemon.ServiceStatus {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			out, err := execute(t, "client", "daemon", "status", "--config", cfgPath, "--socket", sock, "--state-file", statePath, "--json")
			if err == nil {
				env := decodeEnvelope(t, out)
				var st daemon.ServiceStatus
				if json.Unmarshal(env.Data, &st) == nil && pred(st) {
					return st
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
		return daemon.ServiceStatus{}
	}

	waitStatus("initial srv1 cursor=1", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && st.ServerURL == srv1.URL && st.Cursor == 1 && st.LastError == ""
	})

	// Run `hbots client logout` while daemon is running.
	_, err := execute(t, "client", "logout", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitOK)

	waitStatus("daemon picks up logout", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && strings.Contains(st.LastError, "未登录") && st.Cursor == 0
	})

	// Run `hbots client login` with a different server and token while daemon is running.
	_, err = execute(t, "client", "login", "--config", cfgPath, "--url", srv2.URL, "--token", tok2, "--json")
	mustExitCode(t, err, ExitOK)

	waitStatus("daemon switches to srv2 and notifies seq=1", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && st.ServerURL == srv2.URL && st.Cursor == 1 && st.LastError == ""
	})

	_, err = execute(t, "client", "daemon", "stop", "--socket", sock, "--json")
	mustExitCode(t, err, ExitOK)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("foreground daemon returned error: %v\n%s", err, daemonOut.String())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("foreground daemon did not exit after stop")
	}

	calls := stub.snapshot()
	if len(calls) != 2 || calls[0][1] != "from-srv1" || calls[1][1] != "from-srv2" {
		t.Fatalf("unexpected notification sequence across credential switch: %+v", calls)
	}
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	if strings.Contains(string(rawState), testClientToken) || strings.Contains(string(rawState), tok2) {
		t.Fatalf("state file leaked plaintext token:\n%s", rawState)
	}
}

func TestClientDaemonForegroundStartsUnauthenticatedAndSelfHealsOnLoginAndCorruptConfig(t *testing.T) {
	clearClientEnv(t)

	const (
		oldTok   = "bg_user_expired_token_001"
		validTok = "bg_user_fresh_token_002"
	)
	var mu sync.Mutex
	includeSecond := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+validTok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		second := includeSecond
		mu.Unlock()
		msgs := []map[string]any{{
			"seq": 1, "kind": "notice", "read": false,
			"payload": map[string]any{"title": "新令牌通知", "body": "after-login"},
		}}
		if second {
			msgs = append(msgs, map[string]any{
				"seq": 2, "kind": "notice", "read": false,
				"payload": map[string]any{"title": "恢复通知", "body": "after-corrupt-heal"},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{"messages": msgs},
		})
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, ".hbots", "client.yaml")
	sock := testSocketPath(t)
	statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")

	stub := &syncStubNotifier{}
	orig := newClientDaemonNotifier
	newClientDaemonNotifier = func() clientapp.Notifier { return stub }
	t.Cleanup(func() { newClientDaemonNotifier = orig })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	var daemonOut strings.Builder
	root.SetOut(&daemonOut)
	root.SetErr(&daemonOut)
	// Start foreground daemon BEFORE any login (simulating launchd/systemd autostart).
	root.SetArgs([]string{
		"client", "daemon", "start", "--foreground",
		"--config", cfgPath, "--socket", sock, "--state-file", statePath,
		"--interval", "25ms",
	})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	waitStatus := func(desc string, pred func(daemon.ServiceStatus) bool) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			out, err := execute(t, "client", "daemon", "status", "--config", cfgPath, "--socket", sock, "--state-file", statePath, "--json")
			if err == nil {
				env := decodeEnvelope(t, out)
				var st daemon.ServiceStatus
				if json.Unmarshal(env.Data, &st) == nil && pred(st) {
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	waitStatus("unauthenticated foreground daemon running", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && strings.Contains(st.LastError, "未登录")
	})

	// Login with old/expired token -> daemon picks it up and hits HTTP 401.
	_, err := execute(t, "client", "login", "--config", cfgPath, "--url", srv.URL, "--token", oldTok, "--json")
	mustExitCode(t, err, ExitOK)
	waitStatus("daemon hits 401 with expired token", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && st.ServerURL == srv.URL && strings.Contains(st.LastError, "HTTP 401")
	})

	// Re-login with valid token -> daemon reloads automatically on next poll and notifies seq=1.
	_, err = execute(t, "client", "login", "--config", cfgPath, "--url", srv.URL, "--token", validTok, "--json")
	mustExitCode(t, err, ExitOK)
	waitStatus("daemon recovers with valid token and cursor=1", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && st.ServerURL == srv.URL && st.Cursor == 1 && st.LastError == ""
	})

	// Corrupt config file -> daemon stays alive and records config error.
	if err := os.WriteFile(cfgPath, []byte("gateway_url: [bad\n"), 0o600); err != nil {
		t.Fatalf("corrupt config: %v", err)
	}
	waitStatus("daemon reports corrupt config error", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && strings.Contains(st.LastError, "读取客户端配置失败")
	})

	// Restore valid config -> daemon self-heals and delivers seq=2 without duplicating seq=1.
	mu.Lock()
	includeSecond = true
	mu.Unlock()
	if err := os.WriteFile(cfgPath, []byte("gateway_url: "+srv.URL+"\naccess_token: "+validTok+"\n"), 0o600); err != nil {
		t.Fatalf("restore config: %v", err)
	}
	waitStatus("daemon self-heals to cursor=2", func(st daemon.ServiceStatus) bool {
		return st.State == "running" && st.Cursor == 2 && st.LastError == ""
	})

	_, err = execute(t, "client", "daemon", "stop", "--socket", sock, "--json")
	mustExitCode(t, err, ExitOK)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("foreground daemon returned error: %v\n%s", err, daemonOut.String())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("foreground daemon did not exit after stop")
	}

	calls := stub.snapshot()
	if len(calls) != 2 || calls[0][1] != "after-login" || calls[1][1] != "after-corrupt-heal" {
		t.Fatalf("unexpected notification calls: %+v", calls)
	}
	if strings.Contains(daemonOut.String(), oldTok) || strings.Contains(daemonOut.String(), validTok) {
		t.Fatalf("daemon output leaked token:\n%s", daemonOut.String())
	}
}

func TestClientDaemonHonorsExplicitFlagAndEnvPrecedenceOnRelogin(t *testing.T) {
	clearClientEnv(t)

	const (
		envTok = "bg_user_env_override_tok"
		cfgTok = "bg_user_config_file_tok"
	)

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cfgTok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{
				"messages": []map[string]any{{
					"seq": 1, "kind": "notice", "read": false,
					"payload": map[string]any{"title": "SRV1", "body": "url-flag-kept"},
				}},
			},
		})
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+envTok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{
				"messages": []map[string]any{{
					"seq": 1, "kind": "notice", "read": false,
					"payload": map[string]any{"title": "SRV2", "body": "env-tok-kept"},
				}},
			},
		})
	}))
	defer srv2.Close()

	waitStatus := func(t *testing.T, cfgPath, sock, statePath, desc string, pred func(daemon.ServiceStatus) bool) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			out, err := execute(t, "client", "daemon", "status", "--config", cfgPath, "--socket", sock, "--state-file", statePath, "--json")
			if err == nil {
				env := decodeEnvelope(t, out)
				var st daemon.ServiceStatus
				if json.Unmarshal(env.Data, &st) == nil && pred(st) {
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	// Case 1: HBOTS_TOKEN env var takes precedence over config.yaml access_token,
	// while gateway_url still hot-reloads from config.yaml.
	t.Run("HBOTS_TOKEN overrides config token while URL hot-reloads", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("HBOTS_TOKEN", envTok)

		tmp := t.TempDir()
		cfgPath := filepath.Join(tmp, ".hbots", "client.yaml")
		sock := testSocketPath(t)
		statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")
		if err := config.SaveClient(cfgPath, srv1.URL, "ignored_initial_tok"); err != nil {
			t.Fatal(err)
		}

		stub := &syncStubNotifier{}
		orig := newClientDaemonNotifier
		newClientDaemonNotifier = func() clientapp.Notifier { return stub }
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

		waitStatus(t, cfgPath, sock, statePath, "srv1 rejects envTok with 401", func(st daemon.ServiceStatus) bool {
			return st.State == "running" && st.ServerURL == srv1.URL && strings.Contains(st.LastError, "HTTP 401")
		})

		// Update config.yaml to point to srv2 with a different token -> URL switches to srv2,
		// and HBOTS_TOKEN (envTok) still overrides cfgTok so srv2 accepts it!
		if err := config.SaveClient(cfgPath, srv2.URL, cfgTok); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, cfgPath, sock, statePath, "srv2 succeeds with HBOTS_TOKEN", func(st daemon.ServiceStatus) bool {
			return st.State == "running" && st.ServerURL == srv2.URL && st.Cursor == 1 && st.LastError == ""
		})

		_, err := execute(t, "client", "daemon", "stop", "--socket", sock, "--json")
		mustExitCode(t, err, ExitOK)
		if err := <-done; err != nil {
			t.Fatalf("foreground daemon error: %v", err)
		}
		calls := stub.snapshot()
		if len(calls) != 1 || calls[0][1] != "env-tok-kept" {
			t.Fatalf("unexpected notifications: %+v", calls)
		}
	})

	// Case 2: explicit --url flag takes precedence over config.yaml gateway_url,
	// while access_token still hot-reloads from config.yaml.
	t.Run("--url flag overrides config URL while token hot-reloads", func(t *testing.T) {
		clearClientEnv(t)

		tmp := t.TempDir()
		cfgPath := filepath.Join(tmp, ".hbots", "client.yaml")
		sock := testSocketPath(t)
		statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")
		if err := config.SaveClient(cfgPath, srv2.URL, "wrong_tok"); err != nil {
			t.Fatal(err)
		}

		stub := &syncStubNotifier{}
		orig := newClientDaemonNotifier
		newClientDaemonNotifier = func() clientapp.Notifier { return stub }
		t.Cleanup(func() { newClientDaemonNotifier = orig })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		root := newRootCmd()
		var daemonOut strings.Builder
		root.SetOut(&daemonOut)
		root.SetErr(&daemonOut)
		root.SetArgs([]string{
			"client", "daemon", "start", "--foreground",
			"--config", cfgPath, "--url", srv1.URL,
			"--socket", sock, "--state-file", statePath,
			"--interval", "25ms",
		})
		done := make(chan error, 1)
		go func() { done <- root.ExecuteContext(ctx) }()

		waitStatus(t, cfgPath, sock, statePath, "srv1 rejects wrong_tok", func(st daemon.ServiceStatus) bool {
			return st.State == "running" && st.ServerURL == srv1.URL && strings.Contains(st.LastError, "HTTP 401")
		})

		// Update config.yaml with srv2 URL and cfgTok -> --url keeps srv1 while token reloads to cfgTok!
		_, err := execute(t, "client", "login", "--config", cfgPath, "--url", srv2.URL, "--token", cfgTok, "--json")
		mustExitCode(t, err, ExitOK)

		waitStatus(t, cfgPath, sock, statePath, "srv1 succeeds with reloaded cfgTok", func(st daemon.ServiceStatus) bool {
			return st.State == "running" && st.ServerURL == srv1.URL && st.Cursor == 1 && st.LastError == ""
		})

		_, err = execute(t, "client", "daemon", "stop", "--socket", sock, "--json")
		mustExitCode(t, err, ExitOK)
		if err := <-done; err != nil {
			t.Fatalf("foreground daemon error: %v", err)
		}
		calls := stub.snapshot()
		if len(calls) != 1 || calls[0][1] != "url-flag-kept" {
			t.Fatalf("unexpected notifications: %+v", calls)
		}
	})
}
