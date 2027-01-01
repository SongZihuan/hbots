package tests_test

import (
	"context"
	"crypto/rand"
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
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

func TestE2EAuthSignBoundUser(t *testing.T) {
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
		"parent.bound.star": `pipeline(name = "parent.bound", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    env.auth.sign(channel = "telegram", external_id = inputs["external_id"], pipeline = "child.bound", inputs = {"n": 1})
    return ctx.command("child.bound", {"n": 1}, secrets = ["token"])
`,
		"child.bound.star": `pipeline(name = "child.bound", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), capacity = "requester", issuer = "channel:telegram")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"child.approver.star": `pipeline(name = "child.approver", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), capacity = "approver")
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"parent.approver.star": `pipeline(name = "parent.approver", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    env.auth.sign(channel = "telegram", external_id = inputs["external_id"], pipeline = "child.approver", inputs = {"n": 1})
    return ctx.command("child.approver", {"n": 1}, secrets = ["token"])
`,
		"parent.unbound.star": `pipeline(name = "parent.unbound", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    env.auth.sign(channel = "telegram", external_id = "missing", pipeline = "child.bound", inputs = {"n": 1})
    return {"signed": True}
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
	cfg, err := app.Load(cfgPath)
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
	bound, err := authSetup.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	if err := authSetup.PutChannelBinding("telegram", "10001", bound.ID); err != nil {
		t.Fatal(err)
	}
	if err := authSetup.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.ServeApp(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway ServeApp: %v", err)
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

	okResp := postCapacityREST(t, base+"/v1/command", staticToken, map[string]any{
		"pipeline": "parent.bound", "inputs": map[string]any{"external_id": "10001"},
	})
	if okResp.status != http.StatusOK || !strings.Contains(okResp.body, `"completed"`) || !strings.Contains(okResp.body, bound.ID) {
		t.Fatalf("bound child call = %d %s", okResp.status, okResp.body)
	}
	if strings.Contains(okResp.body, "hbsc1:") {
		t.Fatalf("command output leaked signed token: %s", okResp.body)
	}
	denyApprover := postCapacityREST(t, base+"/v1/command", staticToken, map[string]any{
		"pipeline": "parent.approver", "inputs": map[string]any{"external_id": "10001"},
	})
	if denyApprover.status == http.StatusOK && strings.Contains(denyApprover.body, `"completed"`) {
		t.Fatalf("bound requester ticket accepted as approver: %d %s", denyApprover.status, denyApprover.body)
	}
	unbound := postCapacityREST(t, base+"/v1/command", staticToken, map[string]any{"pipeline": "parent.unbound"})
	if unbound.status == http.StatusOK && strings.Contains(unbound.body, `"completed"`) {
		t.Fatalf("unbound sign succeeded: %d %s", unbound.status, unbound.body)
	}
}
