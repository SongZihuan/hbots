package botgate_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

func TestConfigValidateRequiresPaths(t *testing.T) {
	t.Parallel()

	cfg := botgate.Config{}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}

	cfg = validConfig(t)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	t.Parallel()

	if _, err := botgate.New(botgate.Config{}); err == nil {
		t.Fatal("expected New to reject invalid Config")
	}
}

func TestFacadeLifecycleQueryCommandBackgroundRunClose(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	g := inst.Gate()
	if g == nil {
		t.Fatal("Gate returned nil")
	}

	q, err := g.Query(context.Background(), gate.ExecuteRequest{PipelineName: "ping"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if q.Output["ok"] != true {
		t.Fatalf("unexpected query output: %#v", q.Output)
	}

	c, err := g.Command(context.Background(), gate.ExecuteRequest{
		PipelineName: "echo",
		Inputs:       map[string]any{"text": "hello"},
	})
	if err != nil {
		t.Fatalf("Command: %v", err)
	}
	if c.Output["text"] != "hello" {
		t.Fatalf("unexpected command output: %#v", c.Output)
	}

	var started atomic.Bool
	inst.AddBackground("probe", func(ctx context.Context) error {
		started.Store(true)
		<-ctx.Done()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !started.Load() {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("background task did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after context cancel")
	}

	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("idempotent Close: %v", err)
	}
}

func TestStdlibTypesSatisfyPublicOptionsWithoutInternal(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	var secrets plugin.SecretLookup = stdlibSecret{}
	var loop plugin.BackgroundLoop = func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}

	inst, err := botgate.New(cfg,
		botgate.WithSecretProvider("vault", secrets),
		botgate.WithPlugin(stdlibPlugin{}),
	)
	if err != nil {
		t.Fatalf("New with stdlib providers: %v", err)
	}
	defer func() { _ = inst.Close() }()

	inst.AddBackground("stdlib-loop", loop)

	got, err := inst.Gate().Query(context.Background(), gate.ExecuteRequest{PipelineName: "secret-ref"})
	if err != nil {
		t.Fatalf("Query secret-ref: %v", err)
	}
	if got.Output["ref"] != "<secret:vault.token>" {
		t.Fatalf("expected opaque secret handle, got %#v", got.Output)
	}
}

type stdlibSecret struct{}

func (stdlibSecret) Get(context.Context, string) (string, error) {
	return "super-secret", nil
}

type stdlibPlugin struct{}

func (stdlibPlugin) Name() string { return "stdlib-plugin" }

func (stdlibPlugin) Register(r plugin.Registrar) error {
	r.RegisterSecretProvider("plugin-vault", stdlibSecret{})
	r.AddBackground("plugin-loop", func(ctx context.Context, _ plugin.Host) error {
		<-ctx.Done()
		return nil
	})
	return nil
}

func validConfig(t *testing.T) botgate.Config {
	t.Helper()
	dir := t.TempDir()
	return botgate.Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    filepath.Join(dir, "pipelines"),
	}
}

func writeKernelPipelines(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}
	files := map[string]string{
		"ping.star": `pipeline(name = "ping", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`,
		"echo.star": `pipeline(name = "echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"text": inputs.get("text", "")}
`,
		"secret-ref.star": `pipeline(name = "secret-ref", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ref": str(ctx.secret("vault", "token"))}
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}
