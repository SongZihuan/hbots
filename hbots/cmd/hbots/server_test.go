package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestServerInitAndForegroundLifecycle(t *testing.T) {
	home := t.TempDir()
	initOut, err := execute(t, "server", "init", "--home", home)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, initOut)
	}
	if err := app.Validate(home, ""); err != nil {
		t.Fatalf("app.Validate: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	buf := new(strings.Builder)
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs([]string{"server", "start", "--home", home})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	deadline := time.Now().Add(8 * time.Second)
	var st app.Status
	for time.Now().Before(deadline) {
		st, err = app.Probe(context.Background(), home)
		if err == nil && st.State == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.State != "running" || st.PID == 0 {
		t.Fatalf("status = %+v err=%v", st, err)
	}

	haltCtx, haltCancel := context.WithTimeout(context.Background(), app.ShutdownBudgetForHome(home, "")+5*time.Second)
	defer haltCancel()
	if err := app.Halt(haltCtx, home); err != nil {
		t.Fatalf("halt: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server start: %v\n%s", err, buf.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatal("server start did not exit after halt")
	}
	if _, err := os.Stat(filepath.Join(home, "control.sock")); !os.IsNotExist(err) {
		t.Fatalf("control.sock still present: %v", err)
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

func TestServerPairEndToEndCLI(t *testing.T) {
	home := t.TempDir()
	if out, err := execute(t, "server", "init", "--home", home); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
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
	authMe := `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`
	if err := os.WriteFile(filepath.Join(home, "pipelines", "auth.me.star"), []byte(authMe), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	buf := new(strings.Builder)
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs([]string{"server", "start", "--home", home})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	t.Cleanup(func() {
		haltCtx, haltCancel := context.WithTimeout(context.Background(), app.ShutdownBudgetForHome(home, "")+5*time.Second)
		defer haltCancel()
		_ = app.Halt(haltCtx, home)
		cancel()
		select {
		case err := <-done:
			_ = err
		case <-time.After(5 * time.Second):
		}
	})

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := app.Probe(context.Background(), home); err == nil && st.State == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	pairOut, err := execute(t, "server", "pair", "--home", home)
	if err != nil {
		t.Fatalf("server pair: %v\n%s", err, pairOut)
	}
	code := extractLastLine(t, pairOut)

	tok1 := redeemCLI(t, "http://"+addr, code, http.StatusOK)
	if status := queryAuthMe(t, "http://"+addr, tok1); status != http.StatusOK {
		t.Fatalf("auth.me with paired token status = %d, want 200", status)
	}
	if _, err := execute(t, "server", "pair", "--home", home); err == nil || !strings.Contains(err.Error(), "管理员侧的用户创建流程") {
		t.Fatalf("default pair after admin exists err = %v", err)
	}

	recOut, err := execute(t, "server", "pair", "--home", home, "--recover", "admin", "--revoke-old")
	if err != nil {
		t.Fatalf("server pair --recover: %v\n%s", err, recOut)
	}
	recCode := extractLastLine(t, recOut)
	if status := queryAuthMe(t, "http://"+addr, tok1); status != http.StatusOK {
		t.Fatalf("old token should still work before recover redemption: %d", status)
	}
	tok2 := redeemCLI(t, "http://"+addr, recCode, http.StatusOK)
	if status := queryAuthMe(t, "http://"+addr, tok2); status != http.StatusOK {
		t.Fatalf("new token should work after recover redemption: %d", status)
	}
	if status := queryAuthMe(t, "http://"+addr, tok1); status == http.StatusOK {
		t.Fatalf("old token should be revoked after --revoke-old redemption")
	}
	if strings.Contains(buf.String(), code) || strings.Contains(buf.String(), recCode) {
		t.Fatal("pairing code leaked to server stdout/stderr")
	}
}

func extractLastLine(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	got := strings.TrimSpace(lines[len(lines)-1])
	if len(got) != 64 {
		t.Fatalf("unexpected pairing code %q in output:\n%s", got, out)
	}
	return got
}

func redeemCLI(t *testing.T, baseURL, code string, wantStatus int) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"code": code})
	resp, err := http.Post(baseURL+"/v1/ops/pair", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("POST /v1/ops/pair = %d %s, want %d", resp.StatusCode, body, wantStatus)
	}
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(body, &out)
	return out.Token
}

func queryAuthMe(t *testing.T, baseURL, token string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/query", strings.NewReader(`{"pipeline":"auth.me"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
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
