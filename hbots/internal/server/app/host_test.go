package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

func TestDefaultHomeAndOverride(t *testing.T) {
	got, err := app.ResolveHome("")
	if err != nil {
		t.Fatal(err)
	}
	want, err := app.DefaultHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("app.ResolveHome(\"\") = %q, want %q", got, want)
	}
	if !strings.HasSuffix(filepath.ToSlash(got), "/.hbots/server") {
		t.Fatalf("default home = %q, want suffix /.hbots/server", got)
	}

	override := filepath.Join(t.TempDir(), "custom-home")
	got, err = app.ResolveHome(override)
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(override)
	if err != nil {
		t.Fatal(err)
	}
	if got != abs {
		t.Fatalf("app.ResolveHome(override) = %q, want %q", got, abs)
	}
}

func TestInitValidateAndConfig(t *testing.T) {
	home := t.TempDir()
	if err := app.Init(home); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config.yaml")); err != nil {
		t.Fatalf("config.yaml: %v", err)
	}
	if err := app.Validate(home, ""); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := app.Init(home); err != nil {
		t.Fatalf("second init should be idempotent: %v", err)
	}
}

func TestInitWithTemplateFailClosedAndForce(t *testing.T) {
	// --force without --template fails.
	if _, err := app.InitWithOptions(t.TempDir(), app.InitOptions{Force: true}); err == nil {
		t.Fatal("expected error for --force without --template")
	}

	// Unknown template fails without creating home directory.
	unknownHome := filepath.Join(t.TempDir(), "unknown-home")
	if _, err := app.InitWithOptions(unknownHome, app.InitOptions{Template: "no-such-tpl"}); err == nil || !strings.Contains(err.Error(), "github-pr-triage") {
		t.Fatalf("unknown template err = %v", err)
	}
	if _, err := os.Stat(unknownHome); !os.IsNotExist(err) {
		t.Fatalf("unknown template should not create home dir: %v", err)
	}

	// Conflict before init completes leaves no half-initialized config.yaml or keys/.
	conflictHome := t.TempDir()
	pipeDir := filepath.Join(conflictHome, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("# keep existing\n")
	conflictFile := filepath.Join(pipeDir, "auth.me.star")
	if err := os.WriteFile(conflictFile, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.InitWithOptions(conflictHome, app.InitOptions{Template: "github-pr-triage"}); err == nil || !strings.Contains(err.Error(), "auth.me.star") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(conflictHome, "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("config.yaml must not be created on template conflict: %v", err)
	}
	if _, err := os.Stat(filepath.Join(conflictHome, "keys")); !os.IsNotExist(err) {
		t.Fatalf("keys/ must not be created on template conflict: %v", err)
	}
	if raw, err := os.ReadFile(conflictFile); err != nil || !bytes.Equal(raw, sentinel) {
		t.Fatalf("conflict file altered: err=%v raw=%q", err, raw)
	}

	// Fresh init with template succeeds and passes Validate.
	freshHome := filepath.Join(t.TempDir(), "fresh")
	res, err := app.InitWithOptions(freshHome, app.InitOptions{Template: "github-pr-triage"})
	if err != nil {
		t.Fatalf("InitWithOptions fresh: %v", err)
	}
	if res.Template != "github-pr-triage" || len(res.Files) == 0 {
		t.Fatalf("unexpected InitResult: %+v", res)
	}
	if err := app.Validate(freshHome, ""); err != nil {
		t.Fatalf("Validate after template init: %v", err)
	}

	// Custom config.yaml is preserved on --force overwrite.
	customCfg := []byte("workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"127.0.0.1:9090\"\n")
	if err := os.WriteFile(filepath.Join(freshHome, "config.yaml"), customCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.InitWithOptions(freshHome, app.InitOptions{Template: "github-pr-triage"}); err == nil {
		t.Fatal("expected second init with template to reject conflicts")
	}
	if _, err := app.InitWithOptions(freshHome, app.InitOptions{Template: "github-pr-triage", Force: true}); err != nil {
		t.Fatalf("InitWithOptions --force: %v", err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(freshHome, "config.yaml"))
	if err != nil || !bytes.Equal(gotCfg, customCfg) {
		t.Fatalf("custom config.yaml was modified by --force: err=%v got=%q", err, gotCfg)
	}
}

func TestControlSocketStatusStopAndStaleCleanup(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- app.Run(ctx, home, "") }()

	st := waitRunning(t, home)
	if st.State != "running" || st.PID == 0 || st.Home != home || st.StartedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	if _, err := os.Stat(app.SocketPath(home)); err != nil {
		t.Fatalf("control.sock: %v", err)
	}

	if err := app.Run(context.Background(), home, ""); !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("second run err = %v, want ErrAlreadyRunning", err)
	}

	if err := app.Halt(context.Background(), home); err != nil {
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
	if _, err := os.Stat(app.SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present: %v", err)
	}

	if err := os.WriteFile(app.SocketPath(home), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- app.Run(ctx2, home, "") }()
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
	st, err := app.Probe(context.Background(), home)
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
	if err := app.Init(home); err != nil {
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

func waitRunning(t *testing.T, home string) app.Status {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		st, err := app.Probe(context.Background(), home)
		if err == nil && st.State == "running" {
			return st
		}
		last = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("server not running: %v", last)
	return app.Status{}
}

func TestStatusJSONShape(t *testing.T) {
	raw, err := json.Marshal(app.Status{OK: true, State: "running", PID: 7, Home: "/tmp/h"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"ok"`, `"state"`, `"pid"`, `"home"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("status json missing %s: %s", key, raw)
		}
	}
}

func TestPairOverControlSocketAndOpsHTTP(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- app.Run(ctx, home, "") }()

	st := waitRunning(t, home)
	baseURL := "http://" + st.Addr

	// --revoke-old without --recover fails immediately.
	if _, err := app.Pair(context.Background(), home, app.PairRequest{RevokeOld: true}); err == nil {
		t.Fatal("expected error for --revoke-old without --recover")
	}

	// Bootstrap pairing via control.sock.
	issued, err := app.Pair(context.Background(), home, app.PairRequest{})
	if err != nil {
		t.Fatalf("Pair bootstrap: %v", err)
	}
	if issued.Mode != "bootstrap" || len(issued.Code) != 64 {
		t.Fatalf("unexpected pair result: %+v", issued)
	}

	// Ensure pairing code is never written anywhere under home.
	assertNoDiskLeak(t, home, issued.Code)

	// Redeem via POST /v1/ops/pair.
	redeemed, status := postPair(t, baseURL, map[string]any{"code": issued.Code})
	if status != http.StatusOK || redeemed.Token == "" || redeemed.User.Name != "admin" {
		t.Fatalf("ops pair redeem: status=%d resp=%+v", status, redeemed)
	}
	assertNoDiskLeak(t, home, issued.Code)

	// Second redeem of same code fails with 401.
	if _, status := postPair(t, baseURL, map[string]any{"code": issued.Code}); status != http.StatusUnauthorized {
		t.Fatalf("reused code status = %d, want 401", status)
	}

	// Default Pair is now rejected.
	if _, err := app.Pair(context.Background(), home, app.PairRequest{}); err == nil || !strings.Contains(err.Error(), "管理员侧的用户创建流程") {
		t.Fatalf("default pair after admin exists err = %v", err)
	}

	// Recover with --revoke-old via control.sock and redeem.
	rec, err := app.Pair(context.Background(), home, app.PairRequest{Recover: "admin", RevokeOld: true})
	if err != nil {
		t.Fatalf("Pair recover: %v", err)
	}
	assertNoDiskLeak(t, home, rec.Code)
	recRedeemed, status := postPair(t, baseURL, map[string]any{"code": rec.Code})
	if status != http.StatusOK || recRedeemed.Token == "" || recRedeemed.RevokedOldTokens != 1 {
		t.Fatalf("recover redeem: status=%d resp=%+v", status, recRedeemed)
	}
	assertNoDiskLeak(t, home, rec.Code)

	// Issue another recovery code, stop/restart server, verify in-memory code did not survive restart.
	recBeforeRestart, err := app.Pair(context.Background(), home, app.PairRequest{Recover: "admin"})
	if err != nil {
		t.Fatalf("Pair before restart: %v", err)
	}
	if err := app.Halt(context.Background(), home); err != nil {
		t.Fatalf("halt: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("run: %v", err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- app.Run(ctx2, home, "") }()
	st2 := waitRunning(t, home)
	if _, status := postPair(t, "http://"+st2.Addr, map[string]any{"code": recBeforeRestart.Code}); status != http.StatusUnauthorized {
		t.Fatalf("code from previous run should not survive restart: status=%d", status)
	}
	cancel2()
	if err := <-errCh2; err != nil {
		t.Fatalf("run2: %v", err)
	}
}

func postPair(t *testing.T, baseURL string, payload map[string]any) (commonopsapi.PairRedeemResponse, int) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(baseURL+"/v1/ops/pair", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out commonopsapi.PairRedeemResponse
	_ = json.Unmarshal(body, &out)
	return out, resp.StatusCode
}

func assertNoDiskLeak(t *testing.T, dir, secret string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSocket != 0 {
			return err
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("secret leaked to %s", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func TestControlNoOAuthGrant(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- app.Run(ctx, home, "") }()
	t.Cleanup(func() {
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("run: %v", err)
		}
	})

	waitRunning(t, home)
	var res map[string]any
	err := localipc.NewClient(app.SocketPath(home), 0).DoJSON(context.Background(), http.MethodPost, "/oauth/grant", map[string]string{"user": "alice"}, &res)
	if err == nil {
		t.Fatalf("expected /oauth/grant on control.sock to fail, got %+v", res)
	}
}

func TestRunReturnsErrorWhenPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	home := t.TempDir()
	if err := app.Init(home); err != nil {
		t.Fatal(err)
	}
	cfg := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + ln.Addr().String() + "\"\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = app.Run(ctx, home, "")
	if err == nil {
		t.Fatal("expected app.Run to return error when listen port is already in use")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected bind error, got context error: %v", err)
	}
}

func TestShutdownBudgetAndForHome(t *testing.T) {
	cases := []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero_uses_default", timeout: 0, want: 30 * time.Second},
		{name: "negative_uses_default", timeout: -5 * time.Second, want: 30 * time.Second},
		{name: "5s_hits_floor", timeout: 5 * time.Second, want: 30 * time.Second},
		{name: "10s_hits_floor", timeout: 10 * time.Second, want: 30 * time.Second},
		{name: "20s_adds_margin", timeout: 20 * time.Second, want: 40 * time.Second},
		{name: "45s_adds_margin", timeout: 45 * time.Second, want: 65 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Server.HTTP.ShutdownTimeout = tc.timeout
			if got := app.ShutdownBudget(cfg); got != tc.want {
				t.Fatalf("ShutdownBudget(%v) = %v, want %v", tc.timeout, got, tc.want)
			}
		})
	}

	if got := app.ShutdownBudgetForHome("", ""); got != 30*time.Second {
		t.Fatalf("ShutdownBudgetForHome(\"\", \"\") = %v, want 30s", got)
	}

	home := t.TempDir()
	cfgContent := "server:\n  http:\n    shutdown_timeout: 45s\n"
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := app.ShutdownBudgetForHome(home, ""); got != 65*time.Second {
		t.Fatalf("ShutdownBudgetForHome(home, \"\") = %v, want 65s", got)
	}
	if got := app.ShutdownBudgetForHome("", cfgPath); got != 65*time.Second {
		t.Fatalf("ShutdownBudgetForHome(\"\", cfgPath) = %v, want 65s", got)
	}
	if got := app.ShutdownBudgetForHome("", home); got != 65*time.Second {
		t.Fatalf("ShutdownBudgetForHome(\"\", homeDir) = %v, want 65s", got)
	}

	missingHome := filepath.Join(t.TempDir(), "missing")
	if got := app.ShutdownBudgetForHome(missingHome, ""); got != 30*time.Second {
		t.Fatalf("ShutdownBudgetForHome(missing) = %v, want 30s", got)
	}

	brokenCfg := filepath.Join(t.TempDir(), "broken.yaml")
	if err := os.WriteFile(brokenCfg, []byte("server: [invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := app.ShutdownBudgetForHome("", brokenCfg); got != 30*time.Second {
		t.Fatalf("ShutdownBudgetForHome(broken) = %v, want 30s", got)
	}
}

func TestHaltContextTimeoutAndCancel(t *testing.T) {
	home := t.TempDir()
	stopCalled := make(chan struct{}, 1)
	ipc, err := localipc.Listen(localipc.Options{
		SocketPath: app.SocketPath(home),
		OnStop: func() {
			select {
			case stopCalled <- struct{}{}:
			default:
			}
		},
		StatusFunc: func() any {
			return app.Status{OK: false, State: "stopping", PID: os.Getpid(), Home: home}
		},
	})
	if err != nil {
		t.Fatalf("localipc.Listen: %v", err)
	}
	errCh := ipc.Start()
	t.Cleanup(func() {
		_ = ipc.Close()
		if err := <-errCh; err != nil {
			t.Errorf("ipc serve: %v", err)
		}
	})

	timeoutCtx, timeoutCancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer timeoutCancel()
	if err := app.Halt(timeoutCtx, home); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Halt timeout err = %v, want wrapping DeadlineExceeded", err)
	}

	select {
	case <-stopCalled:
	case <-time.After(time.Second):
		t.Fatal("OnStop was not invoked")
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	if err := app.Halt(cancelCtx, home); !errors.Is(err, context.Canceled) {
		t.Fatalf("Halt cancel err = %v, want wrapping Canceled", err)
	}
}
