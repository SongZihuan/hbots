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
	"github.com/SongZihuan/hbots/contract"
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

	q, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "ping"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if q.Output["ok"] != true {
		t.Fatalf("unexpected query output: %#v", q.Output)
	}

	c, err := inst.Command(context.Background(), botgate.ExecuteRequest{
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

	waitUntil(t, started.Load, "background task did not start")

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

func TestCloseDuringRunStopsBackgroundBeforeEngineShutdown(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	plug := &lifecyclePlugin{name: "life-run"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()

	waitUntil(t, plug.started.Load, "plugin background did not start")

	if err := inst.Close(); err != nil {
		t.Fatalf("Close during Run: %v", err)
	}
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Close")
	}
	if !plug.released.Load() {
		t.Fatal("expected plugin resource to be released after Close during Run")
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("idempotent Close: %v", err)
	}
}

func TestCloseWithoutRunReleasesPluginResources(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	plug := &lifecyclePlugin{name: "life-idle"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !plug.opened.Load() {
		t.Fatal("expected plugin to open resources during Register")
	}
	if plug.released.Load() {
		t.Fatal("plugin resource released before Close")
	}

	if err := inst.Close(); err != nil {
		t.Fatalf("Close without Run: %v", err)
	}
	if !plug.released.Load() {
		t.Fatal("expected Close without Run to release plugin resources")
	}
}

func TestAdaptBackgroundNilDoesNotPanicOnRun(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg, botgate.WithPlugin(nilAdaptPlugin{}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()

	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestAddBackgroundRejectedAfterRunAndCloseStillCleansPlugins(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	plug := &lifecyclePlugin{name: "life-late"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()
	waitUntil(t, plug.started.Load, "plugin background did not start")
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	var lateRan atomic.Bool
	inst.AddBackground("late", func(context.Context) error {
		lateRan.Store(true)
		return nil
	})
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if lateRan.Load() {
		t.Fatal("late AddBackground after Run must be ignored")
	}
	if !plug.released.Load() {
		t.Fatal("expected plugin resource released after Close")
	}
}

func TestWithPluginAcceptsContractPlugin(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)
	if err := os.WriteFile(filepath.Join(cfg.PipelinesDir, "contract-step.star"), []byte(`pipeline(name = "contract-step", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.contract.ping()
`), 0o644); err != nil {
		t.Fatalf("write contract-step: %v", err)
	}

	inst, err := botgate.New(cfg, botgate.WithPlugin(contractPingPlugin{}))
	if err != nil {
		t.Fatalf("New with contract.Plugin: %v", err)
	}
	defer func() { _ = inst.Close() }()

	got, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "contract-step"})
	if err != nil {
		t.Fatalf("Query contract-step: %v", err)
	}
	if got.Output["ok"] != true {
		t.Fatalf("expected contract step output, got %#v", got.Output)
	}
}

func TestDuplicatePluginRejected(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	_, err := botgate.New(cfg,
		botgate.WithPlugin(contractPingPlugin{}),
		botgate.WithPlugin(contractPingPlugin{}),
	)
	if err == nil {
		t.Fatal("expected duplicate plugin to fail")
	}
}

type contractPingPlugin struct{}

func (contractPingPlugin) Name() string { return "contract-ping" }

func (contractPingPlugin) Register(r contract.Registrar) error {
	r.RegisterStep(contractPingStep{})
	return nil
}

type contractPingStep struct{}

func (contractPingStep) Type() string { return "contract.ping" }
func (contractPingStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (contractPingStep) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

func TestStdlibTypesSatisfyPublicOptionsWithoutInternal(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	var secrets contract.SecretLookup = stdlibSecret{}
	var loop contract.BackgroundLoop = func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}

	inst, err := botgate.New(cfg, botgate.WithPlugin(stdlibPlugin{secret: secrets}))
	if err != nil {
		t.Fatalf("New with stdlib providers: %v", err)
	}
	defer func() { _ = inst.Close() }()

	inst.AddBackground("stdlib-loop", loop)

	got, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "secret-ref"})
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

type lifecyclePlugin struct {
	name     string
	opened   atomic.Bool
	started  atomic.Bool
	released atomic.Bool
}

func (p *lifecyclePlugin) Name() string { return p.name }

func (p *lifecyclePlugin) Register(r contract.Registrar) error {
	p.opened.Store(true)
	r.AddBackground(p.name+"-lifecycle", func(ctx context.Context, _ contract.Host) error {
		p.started.Store(true)
		<-ctx.Done()
		p.released.Store(true)
		return nil
	})
	return nil
}

type nilAdaptPlugin struct{}

func (nilAdaptPlugin) Name() string { return "nil-adapt" }

func (nilAdaptPlugin) Register(r contract.Registrar) error {
	r.AddBackground("nil-adapt", contract.AdaptBackground(nil))
	return nil
}

type stdlibPlugin struct {
	secret contract.SecretLookup
}

func (stdlibPlugin) Name() string { return "stdlib-plugin" }

func (p stdlibPlugin) Register(r contract.Registrar) error {
	r.RegisterSecretProvider("vault", p.secret)
	r.RegisterVarProvider("plugin-vault", stdlibSecret{})
	r.AddBackground("plugin-loop", func(ctx context.Context, _ contract.Host) error {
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

func waitUntil(t *testing.T, ready func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(10 * time.Millisecond)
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

func TestPipelineFacadeInspectValidateAndReload(t *testing.T) {
	dir := t.TempDir()
	pipesDir := filepath.Join(dir, "pipelines")
	writeKernelPipelines(t, pipesDir)

	inst, err := botgate.New(botgate.Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    pipesDir,
	})
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	defer func() { _ = inst.Close() }()

	pipes, err := inst.ListPipelines(context.Background())
	if err != nil || len(pipes) != 3 || pipes[0].Name != "echo" || pipes[1].Name != "ping" || pipes[2].Name != "secret-ref" {
		t.Fatalf("ListPipelines = %+v, %v", pipes, err)
	}
	p, err := inst.GetPipeline(context.Background(), "ping")
	if err != nil || p.Name != "ping" || p.FileName != "ping.star" {
		t.Fatalf("GetPipeline(ping) = %+v, %v", p, err)
	}

	// ValidatePipeline does not mutate runtime.
	added := `pipeline(name = "added", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"added": True}
`
	parsed, err := botgate.ValidatePipeline("added.star", added)
	if err != nil || parsed.Name != "added" {
		t.Fatalf("ValidatePipeline = %+v, %v", parsed, err)
	}

	// Write new file and ReloadPipelines -> immediately queryable.
	if err := os.WriteFile(filepath.Join(pipesDir, "added.star"), []byte(added), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := inst.ReloadPipelines(); err != nil {
		t.Fatalf("ReloadPipelines: %v", err)
	}
	res, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "added"})
	if err != nil || res.Output["added"] != true {
		t.Fatalf("Query(added) = %+v, %v", res, err)
	}

	// Duplicate pipeline name in another file fails ReloadPipelines while preserving active snapshot.
	if err := os.WriteFile(filepath.Join(pipesDir, "dup.star"), []byte(added), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := inst.ReloadPipelines(); err == nil {
		t.Fatal("expected duplicate pipeline reload error")
	}
	if _, err := inst.GetPipeline(context.Background(), "added"); err != nil {
		t.Fatalf("existing snapshot broken after failed reload: %v", err)
	}
}

func TestReadyLifecycleAndBuiltinSteps(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)
	if err := os.WriteFile(filepath.Join(cfg.PipelinesDir, "builtins.star"), []byte(`pipeline(name = "builtins", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    logged = env.call("log", message = "hello")
    listed = env.sys.list_pipelines()
    return {"logged": logged["message"], "count": len(listed["pipelines"])}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	// Run 之前 Ready 通道必须保持未关闭状态
	select {
	case <-inst.Ready():
		t.Fatal("Ready must not be closed before Run")
	default:
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()

	select {
	case <-inst.Ready():
	case <-time.After(3 * time.Second):
		t.Fatal("Ready did not close after Run started")
	}

	res, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "builtins"})
	if err != nil {
		t.Fatalf("Query builtins: %v", err)
	}
	if res.Output["logged"] != "hello" || res.Output["count"] != int64(4) {
		t.Fatalf("unexpected builtin step output: %#v", res.Output)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after cancel")
	}
}

func TestReloadPipelinesMissingDirPreservesCacheAndEmptyDirClearsCache(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	if _, err := inst.GetPipeline(context.Background(), "ping"); err != nil {
		t.Fatalf("GetPipeline(ping) before reload: %v", err)
	}

	// 删除目录后 ReloadPipelines 返回 nil 且保留已加载缓存
	if err := os.RemoveAll(cfg.PipelinesDir); err != nil {
		t.Fatal(err)
	}
	if err := inst.ReloadPipelines(); err != nil {
		t.Fatalf("ReloadPipelines with missing dir: %v", err)
	}
	if pipes, err := inst.ListPipelines(context.Background()); err != nil || len(pipes) != 3 {
		t.Fatalf("expected 3 cached pipelines preserved, got %+v, %v", pipes, err)
	}

	// 重建不含 .star 的空目录后 ReloadPipelines 返回 nil 且清空缓存
	if err := os.MkdirAll(cfg.PipelinesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := inst.ReloadPipelines(); err != nil {
		t.Fatalf("ReloadPipelines with empty dir: %v", err)
	}
	if pipes, err := inst.ListPipelines(context.Background()); err != nil || len(pipes) != 0 {
		t.Fatalf("expected empty cache after empty dir reload, got %+v, %v", pipes, err)
	}
}
