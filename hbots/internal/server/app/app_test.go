package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/cron"
	outhttp "github.com/SongZihuan/hbots/http"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

func TestNewRejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{}); err == nil {
		t.Fatal("expected empty Config to fail")
	}
}

func TestSecretNamespaceIsolationAndHTTPBridge(t *testing.T) {
	app := mustApp(t, nil)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	if err := app.SetSecret("secret", "token", "alpha"); err != nil {
		t.Fatalf("SetSecret secret: %v", err)
	}
	if err := app.SetSecret("op", "token", "bravo"); err != nil {
		t.Fatalf("SetSecret op: %v", err)
	}

	got, err := app.bridge.Get(context.Background(), "secret", "token")
	if err != nil || got != "alpha" {
		t.Fatalf("secret.token = %q, %v", got, err)
	}
	got, err = app.bridge.Resolve(context.Background(), outhttp.SecretRef{Namespace: "op", Key: "token"})
	if err != nil || got != "bravo" {
		t.Fatalf("op.token = %q, %v", got, err)
	}
	if _, err := app.bridge.Get(context.Background(), "secret", "missing"); err == nil {
		t.Fatal("expected missing secret to fail")
	}
	if !app.HasSecret("secret", "token") || app.HasSecret("secret", "missing") {
		t.Fatal("HasSecret did not follow namespaced keys")
	}
	listed := app.ListSecrets()
	if len(listed) != 2 {
		t.Fatalf("ListSecrets = %#v", listed)
	}
	if err := app.DeleteSecret("op", "token"); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
	if app.HasSecret("op", "token") {
		t.Fatal("deleted namespaced secret still present")
	}
}

func TestLifecycleStartStopClosesStores(t *testing.T) {
	dir := t.TempDir()
	cfg := validConfig(t, dir)
	writeSecretPipeline(t, cfg.Kernel.PipelinesDir)

	app, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := app.Gate().Query(context.Background(), gate.ExecuteRequest{PipelineName: "secret-ref"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if out.Output["ref"] != "<secret:secret.token>" {
		t.Fatalf("expected opaque secret handle, got %#v", out.Output)
	}

	if _, err := app.Auth().InitFirstAdmin("admin"); err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	if _, err := app.Tickets().Create("admin", "review", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Create ticket: %v", err)
	}
	if err := app.Notify().Notify(context.Background(), "user:admin", "ping", map[string]any{"ok": true}); err != nil {
		t.Fatalf("Notify: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Start(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
	if err := app.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if app.Gate() != nil || app.Kernel() != nil {
		t.Fatal("stopped app still exposed kernel")
	}
	if err := app.Stop(context.Background()); err != nil {
		t.Fatalf("idempotent Stop: %v", err)
	}

	reopened, err := New(cfg)
	if err != nil {
		t.Fatalf("reopen after Stop: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Stop(context.Background()) })
}

func TestHTTPClientUsesNamespacedResolver(t *testing.T) {
	app := mustApp(t, nil)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })
	if app.HTTP() == nil {
		t.Fatal("expected assembled HTTP client")
	}
	if err := app.SetSecret("secret", "token", "alpha"); err != nil {
		t.Fatal(err)
	}
	got, err := app.bridge.Resolve(context.Background(), outhttp.SecretRef{Namespace: "secret", Key: "token"})
	if err != nil || got != "alpha" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
}

func mustApp(t *testing.T, mutate func(*Config)) *App {
	t.Helper()
	cfg := validConfig(t, t.TempDir())
	if mutate != nil {
		mutate(&cfg)
	}
	app, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return app
}

func validConfig(t *testing.T, dir string) Config {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	return Config{
		Kernel: botgate.Config{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    filepath.Join(dir, "pipelines"),
		},
		Auth:             auth.Config{DBPath: filepath.Join(dir, "auth.db")},
		SignKey:          bytes.Repeat([]byte{1}, 32),
		Secret:           secret.Config{DBPath: filepath.Join(dir, "secret.db"), MasterKey: bytes.Repeat([]byte{2}, 32), PrivateKey: bytes.Repeat([]byte{3}, 32)},
		SecretNamespaces: []string{"secret", "op"},
		HTTP:             outhttp.Config{Timeout: time.Second, MaxResponseBytes: 1 << 20},
		Notify:           notify.Config{DBPath: filepath.Join(dir, "notify.db")},
		Ticket:           ticket.Config{DBPath: filepath.Join(dir, "ticket.db")},
		Cron:             cron.Config{DBPath: filepath.Join(dir, "cron.db")},
	}
}

func TestDefaultCronRunnerInvokesQueryPipelines(t *testing.T) {
	dir := t.TempDir()
	cfg := validConfig(t, dir)
	cfg.Cron.Jobs = []cron.JobSpec{{
		Name:      "poll",
		Interval:  time.Hour,
		Immediate: true,
		Payload:   map[string]any{"pipeline": "secret-ref"},
	}}
	writeSecretPipeline(t, cfg.Kernel.PipelinesDir)

	app, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Start(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range app.Cron().Status() {
			if st.Name == "poll" && !st.LastFinish.IsZero() {
				if st.LastError != "" {
					cancel()
					t.Fatalf("query cron failed: %s", st.LastError)
				}
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("Start: %v", err)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	t.Fatal("cron query job did not finish")
}

func writeSecretPipeline(t *testing.T, dir string) {
	t.Helper()
	src := `pipeline(name = "secret-ref", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ref": str(ctx.secret("secret", "token"))}
`
	if err := os.WriteFile(filepath.Join(dir, "secret-ref.star"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}
