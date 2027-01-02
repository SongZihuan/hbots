package tests_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

func TestHookDedicatedListenerDoesNotExposeOpsOrCommand(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeHookKeys(t, dir)
	pipeline := `pipeline(name = "hook.echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"raw": inputs["raw"], "dedup_key": inputs["dedup_key"]}
`
	if err := os.WriteFile(filepath.Join(dir, "pipelines", "hook.echo.star"), []byte(pipeline), 0o644); err != nil {
		t.Fatal(err)
	}

	free := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}
	pubAddr, hookAddr := free(), free()
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nhook:\n  endpoints:\n    - name: demo\n      secret_header: X-Demo-Secret\n      secret_name: demo_hook_secret\n      dedup_path: id\n      pipeline: hook.echo\nserver:\n  http:\n    addr: \"" + pubAddr + "\"\n    hook_addr: \"" + hookAddr + "\"\n"
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second

	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := hosted.Secrets().Set("demo_hook_secret", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	_ = hosted.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- func() error { h, err := app.New(cfg); if err != nil { return err }; return h.Serve(ctx) }() }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("app Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pubOK, hookOK := false, false
		if resp, err := http.Get("http://" + pubAddr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			pubOK = resp.StatusCode == http.StatusOK
		}
		if conn, err := net.DialTimeout("tcp", hookAddr, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			hookOK = true
		}
		if pubOK && hookOK {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	req, _ := http.NewRequest(http.MethodPost, "http://"+hookAddr+"/v1/hooks/demo", strings.NewReader(`{"id":"e1"}`))
	req.Header.Set("X-Demo-Secret", "demo-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hook POST = %d %s", resp.StatusCode, body)
	}

	for _, path := range []string{"/v1/command", "/v1/query", "/v1/ops/status", "/healthz", "/mcp"} {
		r, err := http.Get("http://" + hookAddr + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusNotFound && r.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("hook listener %s = %d, want 404/405", path, r.StatusCode)
		}
	}

	pubHook, err := http.Post("http://"+pubAddr+"/v1/hooks/demo", "application/json", strings.NewReader(`{"id":"e2"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = pubHook.Body.Close()
	if pubHook.StatusCode != http.StatusNotFound {
		t.Fatalf("public listener must not serve hook callbacks when hook_addr is set, got %d", pubHook.StatusCode)
	}
}

func TestHookCallbackOnPublicListenerRejectsBadSecretAndDedups(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeHookKeys(t, dir)
	pipeline := `pipeline(name = "hook.echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"raw": inputs["raw"], "dedup_key": inputs["dedup_key"]}
`
	if err := os.WriteFile(filepath.Join(dir, "pipelines", "hook.echo.star"), []byte(pipeline), 0o644); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pubAddr := ln.Addr().String()
	_ = ln.Close()

	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nhook:\n  endpoints:\n    - name: demo\n      secret_header: X-Demo-Secret\n      secret_name: demo_hook_secret\n      dedup_path: id\n      pipeline: hook.echo\nserver:\n  http:\n    addr: \"" + pubAddr + "\"\n"
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second

	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := hosted.Secrets().Set("demo_hook_secret", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	_ = hosted.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- func() error { h, err := app.New(cfg); if err != nil { return err }; return h.Serve(ctx) }() }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("app Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get("http://" + pubAddr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	bad, err := http.Post("http://"+pubAddr+"/v1/hooks/demo", "application/json", strings.NewReader(`{"id":"e1"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = bad.Body.Close()
	if bad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing secret status = %d, want 401", bad.StatusCode)
	}

	post := func() int {
		req, _ := http.NewRequest(http.MethodPost, "http://"+pubAddr+"/v1/hooks/demo", strings.NewReader(`{"id":"e1"}`))
		req.Header.Set("X-Demo-Secret", "demo-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	first, second := post(), post()
	if first != http.StatusOK || second != http.StatusOK {
		t.Fatalf("valid and duplicate hook deliveries = %d %d, want 200", first, second)
	}
}

func writeHookKeys(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		if err := os.WriteFile(filepath.Join(dir, "keys", name), bytesRepeatHook(32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func bytesRepeatHook(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}
