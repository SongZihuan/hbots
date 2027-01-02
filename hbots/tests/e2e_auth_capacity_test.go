package tests_test

import (
	"bytes"
	"context"
	"errors"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

func TestE2EAuthVerifyCapacityAndIssuer(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keys", name), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	pipelines := map[string]string{
		"auth.default.star": `pipeline(name = "auth.default", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"auth.requester.star": `pipeline(name = "auth.requester", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin", capacity = "requester", issuer = "gateway")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"auth.approver.star": `pipeline(name = "auth.approver", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin", capacity = "approver")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"auth.issuer.star": `pipeline(name = "auth.issuer", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin", issuer = "ticket")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"parent.capacity.star": `pipeline(name = "parent.capacity", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    return ctx.command("child.capacity", {"n": 1}, secrets = ["token"])
`,
		"child.capacity.star": `pipeline(name = "child.capacity", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
	}
	for name, body := range pipelines {
		if err := os.WriteFile(filepath.Join(dir, "pipelines", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	cfgPath := filepath.Join(dir, "config.yaml")
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n    public_url: \"https://example.com\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	authSetup, err := auth.NewService(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey})
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := authSetup.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	staticToken, _, err := authSetup.IssueToken(adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	gatewayTok, err := authSetup.SignPipelineContext(*adminUser, "auth.default", nil)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := auth.DecodeSignedContext(gatewayTok)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Issuer != auth.IssuerGateway || decoded.Capacity != auth.CapacityRequester {
		t.Fatalf("gateway ticket issuer/capacity = %q/%q", decoded.Issuer, decoded.Capacity)
	}
	if err := authSetup.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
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

	base := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/healthz"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	okDefault := postCapacityREST(t, base+"/v1/query", staticToken, map[string]any{"pipeline": "auth.default"})
	if okDefault.status != http.StatusOK || !strings.Contains(okDefault.body, adminUser.ID) {
		t.Fatalf("default pipeline = %d %s", okDefault.status, okDefault.body)
	}
	okRequester := postCapacityREST(t, base+"/v1/query", staticToken, map[string]any{"pipeline": "auth.requester"})
	if okRequester.status != http.StatusOK || !strings.Contains(okRequester.body, adminUser.ID) {
		t.Fatalf("requester pipeline = %d %s", okRequester.status, okRequester.body)
	}
	denyApprover := postCapacityREST(t, base+"/v1/query", staticToken, map[string]any{"pipeline": "auth.approver"})
	if denyApprover.status != http.StatusForbidden {
		t.Fatalf("admin requester ticket expected 403 for capacity=approver, got %d %s", denyApprover.status, denyApprover.body)
	}
	denyIssuer := postCapacityREST(t, base+"/v1/query", staticToken, map[string]any{"pipeline": "auth.issuer"})
	if denyIssuer.status != http.StatusForbidden {
		t.Fatalf("gateway ticket expected 403 for issuer=ticket, got %d %s", denyIssuer.status, denyIssuer.body)
	}
	chain := postCapacityREST(t, base+"/v1/command", staticToken, map[string]any{"pipeline": "parent.capacity", "inputs": map[string]any{}})
	if chain.status != http.StatusOK || !strings.Contains(chain.body, `"completed"`) || !strings.Contains(chain.body, adminUser.ID) {
		t.Fatalf("call chain default verify = %d %s", chain.status, chain.body)
	}
}

type capacityHTTPResult struct {
	status int
	body   string
}

func postCapacityREST(t *testing.T, url, token string, payload map[string]any) capacityHTTPResult {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return capacityHTTPResult{status: resp.StatusCode, body: string(body)}
}
