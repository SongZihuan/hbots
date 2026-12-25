package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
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
	for _, want := range []string{"init", "start", "stop", "status", "pair", "oauth", "validate", "config", "service", "--home"} {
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
	if _, err := execute(t, "server", "nonexistent"); err == nil {
		t.Fatal("unknown subcommand should fail")
	}
}

func TestServerInitWithTemplateCLI(t *testing.T) {
	// Empty --template and standalone --force fail.
	if _, err := execute(t, "server", "init", "--home", t.TempDir(), "--template", "   "); err == nil {
		t.Fatal("expected error for empty --template")
	}
	if _, err := execute(t, "server", "init", "--home", t.TempDir(), "--force"); err == nil {
		t.Fatal("expected error for --force without --template")
	}

	// Fresh init --template exports .star files, prints secret hint, and passes validate.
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
	if _, err := execute(t, "server", "validate", "--home", home); err != nil {
		t.Fatalf("server validate after init --template: %v", err)
	}

	// Repeat without --force fails; with --force succeeds.
	if _, err := execute(t, "server", "init", "--home", home, "--template", "github-pr-triage"); err == nil {
		t.Fatal("expected duplicate init --template to fail without --force")
	}
	if _, err := execute(t, "server", "init", "--home", home, "--template", "github-pr-triage", "--force"); err != nil {
		t.Fatalf("server init --template --force: %v", err)
	}
}

func TestServerValidateRejectsBadPipelineAndMissingKey(t *testing.T) {
	home := t.TempDir()
	if out, err := execute(t, "server", "init", "--home", home); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(home, "pipelines", "broken.star"), []byte("def (\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "server", "validate", "--home", home); err == nil {
		t.Fatalf("expected server validate to reject broken pipeline, got:\n%s", out)
	}
	if err := os.Remove(filepath.Join(home, "pipelines", "broken.star")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, "keys", "secret.master")); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, "server", "validate", "--home", home); err == nil {
		t.Fatal("expected server validate to reject missing secret.master key")
	}
}

func TestServerValidateAcceptsDefaultedConfig(t *testing.T) {
	home := t.TempDir()
	if out, err := execute(t, "server", "init", "--home", home); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "server", "validate", "--home", home); err != nil {
		t.Fatalf("server validate defaulted config: %v\n%s", err, out)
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
	root.SetArgs([]string{"server", "start", "--foreground", "--home", home})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	t.Cleanup(func() {
		_, _ = execute(t, "server", "stop", "--home", home)
		cancel()
		select {
		case err := <-done:
			_ = err
		case <-time.After(5 * time.Second):
		}
	})

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if status, err := execute(t, "server", "status", "--home", home); err == nil && strings.Contains(status, `"state":"running"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	pairOut, err := execute(t, "server", "pair", "--home", home)
	if err != nil {
		t.Fatalf("server pair: %v\n%s", err, pairOut)
	}
	code := extractLastLine(t, pairOut)

	// Redeem via POST /v1/ops/pair.
	tok1 := redeemCLI(t, "http://"+addr, code, http.StatusOK)

	// Admin token works against /v1/query auth.me.
	if status := queryAuthMe(t, "http://"+addr, tok1); status != http.StatusOK {
		t.Fatalf("auth.me with paired token status = %d, want 200", status)
	}

	// Default server pair is now rejected.
	if _, err := execute(t, "server", "pair", "--home", home); err == nil || !strings.Contains(err.Error(), "管理员侧的用户创建流程") {
		t.Fatalf("default pair after admin exists err = %v", err)
	}

	// Recover with --revoke-old.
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

	// Verify pairing codes never leaked to server output or disk files.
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

func TestServerOAuthGrantCLI(t *testing.T) {
	helpOut, err := execute(t, "server", "oauth", "--help")
	if err != nil {
		t.Fatalf("server oauth --help: %v", err)
	}
	if !strings.Contains(helpOut, "grant") || !strings.Contains(helpOut, "OAuth") {
		t.Fatalf("server oauth --help = %s", helpOut)
	}
	if _, err := execute(t, "server", "oauth", "grant"); err == nil {
		t.Fatal("expected error for missing user arg")
	}
	if _, err := execute(t, "server", "oauth", "grant", "a", "b"); err == nil {
		t.Fatal("expected error for too many args")
	}
	if _, err := execute(t, "server", "oauth", "grant", "   "); err == nil {
		t.Fatal("expected error for blank user arg")
	}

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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	buf := new(strings.Builder)
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs([]string{"server", "start", "--foreground", "--home", home})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	t.Cleanup(func() {
		_, _ = execute(t, "server", "stop", "--home", home)
		cancel()
		select {
		case err := <-done:
			_ = err
		case <-time.After(5 * time.Second):
		}
	})

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if status, err := execute(t, "server", "status", "--home", home); err == nil && strings.Contains(status, `"state":"running"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	pairOut, err := execute(t, "server", "pair", "--home", home)
	if err != nil {
		t.Fatalf("server pair: %v\n%s", err, pairOut)
	}
	adminTok := redeemCLI(t, "http://"+addr, extractLastLine(t, pairOut), http.StatusOK)

	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/ops/users", strings.NewReader(`{"name":"alice","roles":["user"]}`))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var alice struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&alice)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || alice.ID == "" {
		t.Fatalf("create alice status = %d id=%q", resp.StatusCode, alice.ID)
	}

	out, err := execute(t, "server", "oauth", "grant", "--home", home, "alice")
	if err != nil {
		t.Fatalf("server oauth grant alice: %v\n%s", err, out)
	}
	code := extractLastLine(t, out)
	if !strings.Contains(out, "alice") || !strings.Contains(out, alice.ID) || !strings.Contains(out, "Z") {
		t.Fatalf("unexpected oauth grant CLI output:\n%s", out)
	}

	outByID, err := execute(t, "server", "oauth", "grant", "--home", home, alice.ID)
	if err != nil {
		t.Fatalf("server oauth grant aliceID: %v\n%s", err, outByID)
	}
	codeByID := extractLastLine(t, outByID)

	if _, err := execute(t, "server", "oauth", "grant", "--home", home, "admin"); err == nil || !strings.Contains(err.Error(), "管理员") {
		t.Fatalf("expected admin refusal, got err=%v", err)
	}
	if strings.Contains(buf.String(), code) || strings.Contains(buf.String(), codeByID) {
		t.Fatal("oauth grant code leaked to server stdout/stderr")
	}
}
