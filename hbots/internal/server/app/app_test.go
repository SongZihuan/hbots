package app_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/notify"
)

func TestLoadResolvesPathsAndInjectsKeys(t *testing.T) {
	dir := t.TempDir()
	writeKeys(t, dir)
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    ops_addr: \" 127.0.0.1:9090 \"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Kernel.DBPath != filepath.Join(dir, "data", "botgate.db") {
		t.Fatalf("db_path = %q", cfg.Kernel.DBPath)
	}
	if cfg.Server.HTTP.OpsAddr != "127.0.0.1:9090" {
		t.Fatalf("ops_addr = %q, want 127.0.0.1:9090", cfg.Server.HTTP.OpsAddr)
	}
	if len(cfg.Auth.SignKey) == 0 || len(cfg.Secret.MasterKey) != 32 || len(cfg.Secret.PrivateKey) != 32 {
		t.Fatal("expected key files to be injected as bytes")
	}
}

func TestNewResolvesRelativeWorkspaceOnce(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	site := filepath.Join(dir, "site")
	writeKeys(t, site)
	if err := os.MkdirAll(filepath.Join(site, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Workspace = "site"
	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = hosted.Close() })
	if _, err := os.Stat(filepath.Join(site, "data", "auth.db")); err != nil {
		t.Fatalf("expected store under workspace once: %v", err)
	}
	if _, err := os.Stat(filepath.Join(site, "site", "data", "auth.db")); err == nil {
		t.Fatal("relative workspace was joined twice")
	}
}

func TestNewResolvesWhenKernelPathIsAbsolute(t *testing.T) {
	cfg := testConfig(t)
	cfg.Workspace = ""
	cfg.Secret.Namespace = ""
	writePipelines(t, cfg.Kernel.PipelinesDir)
	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hosted.ServeWithOptions(ctx, app.ServeOptions{DisableHTTP: true}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Start: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Start did not return after cancel")
		}
		if err := hosted.Close(); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	select {
	case <-hosted.Ready():
	case err := <-done:
		t.Fatalf("Start exited before Ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for app Ready")
	}
	if err := hosted.Secrets().Set("api_token", "plain-secret"); err != nil {
		t.Fatal(err)
	}
	httpOut, err := hosted.Gate().Command(context.Background(), botgate.ExecuteRequest{PipelineName: "http.request"})
	if err != nil {
		t.Fatalf("default secret namespace: %v", err)
	}
	if httpOut.Output["status"] == nil {
		t.Fatalf("http.request = %#v", httpOut.Output)
	}
}

func TestNotifyRoleFanOutUsesAuthMembers(t *testing.T) {
	cfg := testConfig(t)
	writePipelines(t, cfg.Kernel.PipelinesDir)
	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = hosted.Close() })
	admin, err := hosted.Auth().InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := hosted.Auth().CreateUser("backup", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	bot, err := hosted.Auth().CreateUser("bot", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := hosted.Auth().CreateUser("frozen-admin", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hosted.Auth().FreezeUser(frozen.ID); err != nil {
		t.Fatal(err)
	}
	if err := hosted.Notify().Notify(context.Background(), "role:admin", "approval", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify role:admin: %v", err)
	}
	for _, id := range []string{admin.ID, otherAdmin.ID} {
		got, err := hosted.Notify().List(context.Background(), notify.ListQuery{UserID: id})
		if err != nil || len(got) != 1 || got[0].Kind != "approval" || got[0].UserID != id {
			t.Fatalf("admin %s inbox = %#v err=%v", id, got, err)
		}
	}
	got, err := hosted.Notify().List(context.Background(), notify.ListQuery{UserID: bot.ID})
	if err != nil || len(got) != 0 {
		t.Fatalf("bot inbox = %#v err=%v", got, err)
	}
	got, err = hosted.Notify().List(context.Background(), notify.ListQuery{UserID: frozen.ID})
	if err != nil || len(got) != 0 {
		t.Fatalf("frozen admin inbox = %#v err=%v", got, err)
	}
	shared, err := hosted.Notify().List(context.Background(), notify.ListQuery{Role: "admin"})
	if err != nil || len(shared) != 2 {
		t.Fatalf("role list = %#v err=%v", shared, err)
	}
}

func TestTicketDecisionDoesNotNotifyTicketID(t *testing.T) {
	cfg := testConfig(t)
	writePipelines(t, cfg.Kernel.PipelinesDir)
	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = hosted.Close() })
	admin, err := hosted.Auth().InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	item, err := hosted.Tickets().Create("admin", "ship", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hosted.Tickets().Approve(context.Background(), item.ID, admin.ID, []string{"admin"}, "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := hosted.Notify().List(context.Background(), notify.ListQuery{UserID: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ticket id inbox = %#v", got)
	}
}

func TestAssembleSixPluginsResolveSecretsAndClose(t *testing.T) {
	cfg := testConfig(t)
	writePipelines(t, cfg.Kernel.PipelinesDir)
	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	admin, err := hosted.Auth().InitFirstAdmin("admin")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	token, _, err := hosted.Auth().IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if err := hosted.Secrets().Set("api_token", "plain-secret"); err != nil {
		t.Fatalf("Set secret: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hosted.ServeWithOptions(ctx, app.ServeOptions{DisableHTTP: true}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Start: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Start did not return after cancel")
		}
		if err := hosted.Close(); err != nil {
			t.Errorf("Stop: %v", err)
		}
		if hosted.Gate() != nil || hosted.Kernel() != nil {
			t.Error("expected accessors to hide the kernel after Stop")
		}
	})

	waitQuery(t, hosted, "cron.status", nil, nil)

	got, err := hosted.Gate().Query(context.Background(), botgate.ExecuteRequest{
		PipelineName: "auth.me",
		Secrets:      map[string]string{"token": token},
	})
	if err != nil {
		t.Fatalf("auth.me: %v", err)
	}
	if got.Output["id"] != admin.ID {
		t.Fatalf("auth.me = %#v", got.Output)
	}

	secretOut, err := hosted.Gate().Query(context.Background(), botgate.ExecuteRequest{PipelineName: "secret.ref"})
	if err != nil {
		t.Fatalf("secret.ref: %v", err)
	}
	if secretOut.Output["ref"] != "<secret:secret.api_token>" {
		t.Fatalf("secret ref = %#v", secretOut.Output)
	}
	plain, err := hosted.Secrets().Resolver().Get(context.Background(), "api_token")
	if err != nil || plain != "plain-secret" {
		t.Fatalf("Resolver = %q, %v", plain, err)
	}

	created, err := hosted.Gate().Command(context.Background(), botgate.ExecuteRequest{
		PipelineName: "ticket.create",
		Inputs:       map[string]any{"approver_role": "admin", "summary": "ship"},
	})
	if err != nil {
		t.Fatalf("ticket.create: %v", err)
	}
	if created.Output["status"] != "pending" {
		t.Fatalf("ticket = %#v", created.Output)
	}

	sent, err := hosted.Gate().Command(context.Background(), botgate.ExecuteRequest{
		PipelineName: "notify.send",
		Inputs:       map[string]any{"to": admin.ID, "kind": "notice"},
	})
	if err != nil {
		t.Fatalf("notify.send: %v", err)
	}
	if sent.Output["ok"] != true {
		t.Fatalf("notify = %#v", sent.Output)
	}

	httpOut, err := hosted.Gate().Command(context.Background(), botgate.ExecuteRequest{PipelineName: "http.request"})
	if err != nil {
		t.Fatalf("http.request: %v", err)
	}
	if httpOut.Output["status"] == nil {
		t.Fatalf("http.request = %#v", httpOut.Output)
	}
}

func waitQuery(t *testing.T, hosted *app.App, name string, inputs map[string]any, secrets map[string]string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		if g := hosted.Gate(); g != nil {
			_, last = g.Query(context.Background(), botgate.ExecuteRequest{PipelineName: name, Inputs: inputs, Secrets: secrets})
			if last == nil {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("query %s: %v", name, last)
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	return config.Config{
		Kernel: config.KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    filepath.Join(dir, "pipelines"),
		},
		Auth:   config.AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: config.SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: config.TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: config.NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron:   config.CronConfig{DBPath: filepath.Join(dir, "cron.db")},
	}
}

func writeKeys(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, fill := range map[string]byte{"auth.sign": 's', "secret.master": 'm', "secret.private": 'p'} {
		if err := os.WriteFile(filepath.Join(dir, "keys", name), bytes.Repeat([]byte{fill}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func writePipelines(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"cron.status.star": `pipeline(name = "cron.status", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.cron.status()
`,
		"auth.me.star": `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"secret.ref.star": `pipeline(name = "secret.ref", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ref": str(ctx.secret("secret", "api_token"))}
`,
		"ticket.create.star": `pipeline(name = "ticket.create", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.ticket.create(approver_role = inputs["approver_role"], summary = inputs["summary"])
`,
		"notify.send.star": `pipeline(name = "notify.send", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.notify.send(to = inputs["to"], kind = inputs["kind"])
`,
		"http.request.star": `pipeline(name = "http.request", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.http.request(method = "GET", url = "https://example.com/", secret_headers = {"X-Token": ctx.secret("secret", "api_token")})
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
