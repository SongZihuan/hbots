package gateway_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

func TestInboundListenerDoesNotExposeOpsOrCommand(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeGatewayKeys(t, dir)
	pipeline := `pipeline(name = "inbound.echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"raw": inputs["raw"], "dedup_key": inputs["dedup_key"]}
`
	if err := os.WriteFile(filepath.Join(dir, "pipelines", "inbound.echo.star"), []byte(pipeline), 0o644); err != nil {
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
	pubAddr, inboundAddr := free(), free()
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\ninbound:\n  endpoints:\n    - name: demo\n      secret_header: X-Demo-Secret\n      secret_name: demo_hook_secret\n      dedup_path: id\n      pipeline: inbound.echo\nserver:\n  http:\n    addr: \"" + pubAddr + "\"\n    inbound_addr: \"" + inboundAddr + "\"\n"
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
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
	_ = hosted.Stop(context.Background())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.ServeAppWithOptions(ctx, cfg, gateway.ServeOptions{}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway stopped: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pubOK, inOK := false, false
		if resp, err := http.Get("http://" + pubAddr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			pubOK = resp.StatusCode == http.StatusOK
		}
		if conn, err := net.DialTimeout("tcp", inboundAddr, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			inOK = true
		}
		if pubOK && inOK {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	req, _ := http.NewRequest(http.MethodPost, "http://"+inboundAddr+"/v1/hooks/demo", strings.NewReader(`{"id":"e1"}`))
	req.Header.Set("X-Demo-Secret", "demo-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("inbound POST = %d %s", resp.StatusCode, body)
	}

	for _, path := range []string{"/v1/command", "/v1/query", "/v1/ops/status", "/healthz", "/mcp"} {
		r, err := http.Get("http://" + inboundAddr + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusNotFound && r.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("inbound listener %s = %d, want 404/405", path, r.StatusCode)
		}
	}

	pubHook, err := http.Post("http://"+pubAddr+"/v1/hooks/demo", "application/json", strings.NewReader(`{"id":"e2"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = pubHook.Body.Close()
	if pubHook.StatusCode != http.StatusNotFound {
		t.Fatalf("public listener must not serve inbound hooks when inbound_addr is set, got %d", pubHook.StatusCode)
	}
}

func writeGatewayKeys(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		if err := os.WriteFile(filepath.Join(dir, "keys", name), bytesRepeat(32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func bytesRepeat(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}
