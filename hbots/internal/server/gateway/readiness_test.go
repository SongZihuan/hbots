package gateway

import (
	"bytes"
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
)

func newTestGatewayConfig(t *testing.T, addr string) app.Config {
	t.Helper()
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const asyncCmd = `pipeline(name = "async.job", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
	if err := os.WriteFile(filepath.Join(pipeDir, "async.job.star"), []byte(asyncCmd), 0o644); err != nil {
		t.Fatal(err)
	}
	return app.Config{
		Workspace: dir,
		Kernel: app.KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    pipeDir,
		},
		Auth:   app.AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: app.SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: app.TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: app.NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron:   app.CronConfig{DBPath: filepath.Join(dir, "cron.db")},
		Server: app.ServerConfig{HTTP: app.ListenConfig{
			Addr:              addr,
			ReadHeaderTimeout: 2 * time.Second,
			ShutdownTimeout:   2 * time.Second,
		}},
	}
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestServeAppDoesNotListenBeforeWorkflowReady(t *testing.T) {
	addr := freeTCPAddr(t)
	cfg := newTestGatewayConfig(t, addr)

	entered := make(chan struct{})
	allowStart := make(chan struct{})
	origStart := startApp
	startApp = func(a *app.App, ctx context.Context) error {
		close(entered)
		<-allowStart
		return origStart(a, ctx)
	}
	t.Cleanup(func() { startApp = origStart })

	ctx, cancel := context.WithCancel(context.Background())
	serveErrCh := make(chan error, 1)
	go func() { serveErrCh <- ServeApp(ctx, cfg) }()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for app.Start")
	}

	// Give ServeApp time to verify it does not prematurely bind the public port.
	time.Sleep(100 * time.Millisecond)
	if conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("public port %s was bound before workflow startup completed", addr)
	}

	close(allowStart)

	deadline := time.Now().Add(5 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatal("gateway did not become ready after workflow startup")
	}

	// Immediately invoke an async command once /healthz responds.
	resp, err := http.Post("http://"+addr+"/v1/command", "application/json", strings.NewReader(`{"pipeline":"async.job"}`))
	if err != nil {
		t.Fatalf("POST /v1/command: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("async command status = %d, body = %s", resp.StatusCode, body)
	}

	cancel()
	select {
	case err := <-serveErrCh:
		if err != nil {
			t.Fatalf("ServeApp: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeApp did not exit after cancel")
	}
}

func TestServeAppReturnsErrorWhenStartupFails(t *testing.T) {
	addr := freeTCPAddr(t)
	cfg := newTestGatewayConfig(t, addr)

	boom := errors.New("workflow start failed")
	origStart := startApp
	startApp = func(*app.App, context.Context) error {
		return boom
	}
	t.Cleanup(func() { startApp = origStart })

	err := ServeApp(context.Background(), cfg)
	if !errors.Is(err, boom) {
		t.Fatalf("ServeApp err = %v, want %v", err, boom)
	}
	if conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatalf("public port %s must not be bound after startup failure", addr)
	}
}
