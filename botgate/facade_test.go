package botgate_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thejerf/suture/v4"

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

func startInstance(t *testing.T, inst *botgate.Instance) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Serve(ctx) }()
	select {
	case <-inst.Ready():
	case err := <-done:
		cancel()
		t.Fatalf("Serve exited before Ready: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("Serve did not close Ready")
	}
	return cancel, done
}

func stopInstance(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after context cancel")
	}
}

func assertInvalidStateBeforeAndAfter(t *testing.T, inst *botgate.Instance, phase string) {
	t.Helper()
	ctx := context.Background()
	if _, err := inst.Query(ctx, botgate.ExecuteRequest{PipelineName: "ping"}); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("%s: Query err = %v, want ErrInvalidState", phase, err)
	}
	if _, err := inst.Command(ctx, botgate.ExecuteRequest{PipelineName: "echo"}); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("%s: Command err = %v, want ErrInvalidState", phase, err)
	}
	if _, err := inst.ListPipelines(ctx); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("%s: ListPipelines err = %v, want ErrInvalidState", phase, err)
	}
	if _, err := inst.GetPipeline(ctx, "ping"); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("%s: GetPipeline err = %v, want ErrInvalidState", phase, err)
	}
	if err := inst.ReloadPipelines(); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("%s: ReloadPipelines err = %v, want ErrInvalidState", phase, err)
	}
}

func TestNewHasNoSideEffectsAndInvalidStateBeforeServe(t *testing.T) {
	dir := t.TempDir()
	cfg := botgate.Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    filepath.Join(dir, "does-not-exist"),
	}
	plug := &lifecyclePlugin{name: "life-pure"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := os.Stat(cfg.DBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("New must not create botgate.db, stat err = %v", err)
	}
	if _, err := os.Stat(cfg.WorkflowsDBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("New must not create workflows.db, stat err = %v", err)
	}
	if plug.opened.Load() {
		t.Fatal("New must not invoke plugin Register")
	}
	if plug.started.Load() {
		t.Fatal("New must not start plugin background tasks")
	}

	assertInvalidStateBeforeAndAfter(t, inst, "before Serve")

	parsed, err := botgate.ValidatePipeline("pure.star", `pipeline(name = "pure", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`)
	if err != nil || parsed.Name != "pure" {
		t.Fatalf("ValidatePipeline before Serve = %+v, %v", parsed, err)
	}
}

func TestServeOnceAndInvalidStateAfterReturn(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cancel, done := startInstance(t, inst)
	if err := inst.Serve(context.Background()); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("second Serve while running = %v, want ErrInvalidState", err)
	}
	stopInstance(t, cancel, done)

	if err := inst.Serve(context.Background()); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("second Serve after stop = %v, want ErrInvalidState", err)
	}
	assertInvalidStateBeforeAndAfter(t, inst, "after Serve")
}

func TestFacadeLifecycleQueryCommandBackgroundServe(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var started atomic.Bool
	var released atomic.Bool
	inst.AddBackground("probe", func(ctx context.Context) error {
		started.Store(true)
		<-ctx.Done()
		released.Store(true)
		return nil
	})

	cancel, done := startInstance(t, inst)
	waitUntil(t, started.Load, "background task did not start")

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

	stopInstance(t, cancel, done)
	if !released.Load() {
		t.Fatal("expected background task to finish before Serve returned")
	}
	assertInvalidStateBeforeAndAfter(t, inst, "after cancel")

	// 取消返回后资源已释放，同路径可重新启动新实例。
	inst2, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("second New: %v", err)
	}
	cancel2, done2 := startInstance(t, inst2)
	q2, err := inst2.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "ping"})
	if err != nil || q2.Output["ok"] != true {
		t.Fatalf("restarted Query = %+v, %v", q2, err)
	}
	stopInstance(t, cancel2, done2)
}

func TestCancelDuringServeStopsPluginBackground(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	plug := &lifecyclePlugin{name: "life-run"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cancel, done := startInstance(t, inst)
	waitUntil(t, plug.started.Load, "plugin background did not start")

	stopInstance(t, cancel, done)
	if !plug.released.Load() {
		t.Fatal("expected plugin resource to be released before Serve returned")
	}
}

func TestServeWithCanceledContextDoesNotMountPlugin(t *testing.T) {
	cfg := validConfig(t)
	plug := &lifecyclePlugin{name: "life-canceled"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := inst.Serve(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve with canceled ctx = %v, want context.Canceled", err)
	}
	if plug.opened.Load() || plug.started.Load() || plug.released.Load() {
		t.Fatalf("plugin must not be mounted when Serve ctx is already canceled: opened=%v started=%v released=%v",
			plug.opened.Load(), plug.started.Load(), plug.released.Load())
	}
	if _, err := os.Stat(cfg.DBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Serve with canceled ctx must not create botgate.db, stat err = %v", err)
	}
}

func TestServeEarlyFailureReleasesMountedPlugins(t *testing.T) {
	t.Run("later_plugin_mount_failure", func(t *testing.T) {
		cfg := validConfig(t)
		plugA := &lifecyclePlugin{name: "life-a"}
		closerA := &closerPlugin{name: "closer-a"}
		inst, err := botgate.New(cfg,
			botgate.WithPlugin(plugA),
			botgate.WithPlugin(closerA),
			botgate.WithPlugin(registerFailPlugin{}),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if plugA.opened.Load() || closerA.opened.Load() {
			t.Fatal("New must not invoke plugin Register")
		}

		if err := inst.Serve(context.Background()); err == nil {
			t.Fatal("expected Serve to fail when a plugin Register fails")
		}
		if !plugA.opened.Load() || plugA.started.Load() || plugA.released.Load() {
			t.Fatalf("expected plugA mounted without running unstarted background, opened=%v started=%v released=%v",
				plugA.opened.Load(), plugA.started.Load(), plugA.released.Load())
		}
		if !closerA.opened.Load() || !closerA.closed.Load() {
			t.Fatalf("expected closerA mounted and closed, opened=%v closed=%v",
				closerA.opened.Load(), closerA.closed.Load())
		}
	})

	t.Run("pipeline_init_failure_after_mount", func(t *testing.T) {
		cfg := validConfig(t)
		if err := os.MkdirAll(cfg.PipelinesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg.PipelinesDir, "broken.star"), []byte("def broken(\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		plugA := &lifecyclePlugin{name: "life-after-mount"}
		closerA := &closerPlugin{name: "closer-after-mount"}
		inst, err := botgate.New(cfg,
			botgate.WithPlugin(plugA),
			botgate.WithPlugin(closerA),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		if err := inst.Serve(context.Background()); err == nil {
			t.Fatal("expected Serve to fail when pipeline repo init fails")
		}
		if !plugA.opened.Load() || plugA.started.Load() || plugA.released.Load() {
			t.Fatalf("expected plugA mounted without running unstarted background, opened=%v started=%v released=%v",
				plugA.opened.Load(), plugA.started.Load(), plugA.released.Load())
		}
		if !closerA.opened.Load() || !closerA.closed.Load() {
			t.Fatalf("expected closerA mounted and closed, opened=%v closed=%v",
				closerA.opened.Load(), closerA.closed.Load())
		}
	})
}

func TestAdaptBackgroundNilDoesNotPanicOnServe(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg, botgate.WithPlugin(nilAdaptPlugin{}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cancel, done := startInstance(t, inst)
	time.Sleep(50 * time.Millisecond)
	stopInstance(t, cancel, done)
}

func TestAddBackgroundRejectedAfterServe(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	plug := &lifecyclePlugin{name: "life-late"}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cancel, done := startInstance(t, inst)
	waitUntil(t, plug.started.Load, "plugin background did not start")

	var lateRan atomic.Bool
	inst.AddBackground("late-during-serve", func(context.Context) error {
		lateRan.Store(true)
		return nil
	})
	stopInstance(t, cancel, done)

	inst.AddBackground("late-after-serve", func(context.Context) error {
		lateRan.Store(true)
		return nil
	})
	if lateRan.Load() {
		t.Fatal("late AddBackground after Serve must be ignored")
	}
	if !plug.released.Load() {
		t.Fatal("expected plugin resource released after Serve")
	}
}

func TestPluginAddBackgroundViaHostRunsOnServe(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	plug := &hostBackgroundPlugin{}
	inst, err := botgate.New(cfg, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var preServeStarted atomic.Bool
	var preServeStopped atomic.Bool
	inst.AddBackground("pre-serve-bg", func(ctx context.Context) error {
		preServeStarted.Store(true)
		<-ctx.Done()
		preServeStopped.Store(true)
		return nil
	})

	cancel, done := startInstance(t, inst)
	waitUntil(t, plug.started.Load, "plugin task registered via Host().AddBackground did not start")
	waitUntil(t, preServeStarted.Load, "pre-Serve background task did not start")

	stopInstance(t, cancel, done)
	if !plug.stopped.Load() {
		t.Fatal("expected plugin task registered via Host().AddBackground to stop before Serve returned")
	}
	if !preServeStopped.Load() {
		t.Fatal("expected pre-Serve background task to stop before Serve returned")
	}
}

type hostBackgroundPlugin struct {
	started atomic.Bool
	stopped atomic.Bool
}

func (*hostBackgroundPlugin) Name() string { return "host-bg" }

func (p *hostBackgroundPlugin) Register(r contract.Registrar) error {
	bh, ok := r.Host().(contract.BackgroundHost)
	if !ok {
		return errors.New("registrar host does not implement contract.BackgroundHost")
	}
	bh.AddBackground("host-bg-task", func(ctx context.Context) error {
		p.started.Store(true)
		<-ctx.Done()
		p.stopped.Store(true)
		return nil
	})
	return nil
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
	cancel, done := startInstance(t, inst)
	defer stopInstance(t, cancel, done)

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
	inst.AddBackground("stdlib-loop", loop)
	cancel, done := startInstance(t, inst)
	defer stopInstance(t, cancel, done)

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

type registerFailPlugin struct{}

func (registerFailPlugin) Name() string { return "register-fail" }

func (registerFailPlugin) Register(contract.Registrar) error {
	return errors.New("forced register failure")
}

type closerPlugin struct {
	name   string
	opened atomic.Bool
	closed atomic.Bool
}

func (p *closerPlugin) Name() string { return p.name }

func (p *closerPlugin) Register(contract.Registrar) error {
	p.opened.Store(true)
	return nil
}

func (p *closerPlugin) Close() error {
	p.closed.Store(true)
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
	cancel, done := startInstance(t, inst)
	defer stopInstance(t, cancel, done)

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
	// Serve 之前 Ready 通道必须保持未关闭状态
	select {
	case <-inst.Ready():
		t.Fatal("Ready must not be closed before Serve")
	default:
	}

	cancel, done := startInstance(t, inst)

	res, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "builtins"})
	if err != nil {
		t.Fatalf("Query builtins: %v", err)
	}
	if res.Output["logged"] != "hello" || res.Output["count"] != int64(4) {
		t.Fatalf("unexpected builtin step output: %#v", res.Output)
	}

	stopInstance(t, cancel, done)
}

func TestReloadPipelinesMissingDirPreservesCacheAndEmptyDirClearsCache(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	cancel, done := startInstance(t, inst)
	t.Cleanup(func() { stopInstance(t, cancel, done) })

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

func TestBackgroundTaskErrorIsRestartedBySuture(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}

	var attempts atomic.Int32
	healthy := make(chan struct{})
	inst.AddBackground("flaky", func(ctx context.Context) error {
		n := attempts.Add(1)
		if n < 3 {
			return fmt.Errorf("transient error #%d", n)
		}
		close(healthy)
		<-ctx.Done()
		return ctx.Err()
	})

	cancel, done := startInstance(t, inst)

	select {
	case <-healthy:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatalf("expected suture to restart flaky task 3 times, got %d", attempts.Load())
	}
	if attempts.Load() != 3 {
		cancel()
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}

	res, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "ping"})
	if err != nil || res.Output["ok"] != true {
		cancel()
		t.Fatalf("Query while restarting/recovering = %+v, %v", res, err)
	}

	stopInstance(t, cancel, done)
}

func TestBackgroundTaskReturningNilRunsOnce(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	var userRuns atomic.Int32
	userDone := make(chan struct{})
	var pluginRuns atomic.Int32
	pluginDone := make(chan struct{})

	inst, err := botgate.New(cfg, botgate.WithPlugin(oneShotPlugin{
		onRun: func() {
			if pluginRuns.Add(1) == 1 {
				close(pluginDone)
			}
		},
	}))
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	inst.AddBackground("oneshot-user", func(context.Context) error {
		if userRuns.Add(1) == 1 {
			close(userDone)
		}
		return nil
	})

	cancel, done := startInstance(t, inst)

	for name, ch := range map[string]chan struct{}{
		"oneshot-user":   userDone,
		"oneshot-plugin": pluginDone,
	} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatalf("%s did not run", name)
		}
	}

	time.Sleep(200 * time.Millisecond)

	res, err := inst.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "ping"})
	if err != nil || res.Output["ok"] != true {
		cancel()
		t.Fatalf("Query after nil background return = %+v, %v", res, err)
	}
	if got := userRuns.Load(); got != 1 {
		cancel()
		t.Fatalf("oneshot-user runs = %d, want 1", got)
	}
	if got := pluginRuns.Load(); got != 1 {
		cancel()
		t.Fatalf("oneshot-plugin runs = %d, want 1", got)
	}

	stopInstance(t, cancel, done)
	if got := userRuns.Load(); got != 1 {
		t.Fatalf("oneshot-user runs after stop = %d, want 1", got)
	}
	if got := pluginRuns.Load(); got != 1 {
		t.Fatalf("oneshot-plugin runs after stop = %d, want 1", got)
	}
}

type oneShotPlugin struct {
	onRun func()
}

func (oneShotPlugin) Name() string { return "oneshot-plugin" }

func (p oneShotPlugin) Register(r contract.Registrar) error {
	r.AddBackground("oneshot-plugin", func(context.Context, contract.Host) error {
		if p.onRun != nil {
			p.onRun()
		}
		return nil
	})
	return nil
}

func TestBackgroundTaskTerminateSupervisorTreeStopsServe(t *testing.T) {
	cfg := validConfig(t)
	writeKernelPipelines(t, cfg.PipelinesDir)

	inst, err := botgate.New(cfg)
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}

	var siblingStarted atomic.Bool
	var siblingStopped atomic.Bool
	inst.AddBackground("sibling", func(ctx context.Context) error {
		siblingStarted.Store(true)
		<-ctx.Done()
		siblingStopped.Store(true)
		return ctx.Err()
	})

	fatalCause := errors.New("unrecoverable background fault")
	trigger := make(chan struct{})
	inst.AddBackground("fatal", func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-trigger:
			return fmt.Errorf("%w: %w", suture.ErrTerminateSupervisorTree, fatalCause)
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- inst.Serve(ctx) }()

	select {
	case <-inst.Ready():
	case err := <-done:
		t.Fatalf("Serve exited before Ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not close Ready")
	}

	waitUntil(t, siblingStarted.Load, "sibling background task did not start")
	close(trigger)

	select {
	case err := <-done:
		if !errors.Is(err, suture.ErrTerminateSupervisorTree) {
			t.Fatalf("Serve err = %v, want errors.Is(_, suture.ErrTerminateSupervisorTree)", err)
		}
		if !errors.Is(err, fatalCause) {
			t.Fatalf("Serve err = %v, want errors.Is(_, fatalCause)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not terminate after ErrTerminateSupervisorTree")
	}

	if !siblingStopped.Load() {
		t.Fatal("expected sibling background task to stop before Serve returned")
	}
	assertInvalidStateBeforeAndAfter(t, inst, "after ErrTerminateSupervisorTree")
}

func TestValidatePipelineDir(t *testing.T) {
	t.Parallel()

	if err := botgate.ValidatePipelineDir(""); err == nil {
		t.Fatal("expected empty dir to fail ValidatePipelineDir")
	}

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	if err := botgate.ValidatePipelineDir(missingDir); err == nil {
		t.Fatal("expected missing dir to fail ValidatePipelineDir")
	}

	regularFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := botgate.ValidatePipelineDir(regularFile); err == nil {
		t.Fatal("expected regular file path to fail ValidatePipelineDir")
	}

	emptyDir := t.TempDir()
	if err := botgate.ValidatePipelineDir(emptyDir); err != nil {
		t.Fatalf("expected empty dir to pass ValidatePipelineDir, got %v", err)
	}

	validDir := t.TempDir()
	writeKernelPipelines(t, validDir)
	if err := os.WriteFile(filepath.Join(validDir, "notes.txt"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := botgate.ValidatePipelineDir(validDir); err != nil {
		t.Fatalf("expected valid dir to pass ValidatePipelineDir, got %v", err)
	}
	entries, err := os.ReadDir(validDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".db") {
			t.Fatalf("ValidatePipelineDir must not create database files, found %s", entry.Name())
		}
	}

	syntaxDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(syntaxDir, "broken.star"), []byte("def broken(\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := botgate.ValidatePipelineDir(syntaxDir); err == nil {
		t.Fatal("expected syntax error to fail ValidatePipelineDir")
	}

	invalidDeclDir := t.TempDir()
	invalidDecl := `pipeline(name = "bad-cmd", kind = "command")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`
	if err := os.WriteFile(filepath.Join(invalidDeclDir, "bad.star"), []byte(invalidDecl), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := botgate.ValidatePipelineDir(invalidDeclDir); err == nil {
		t.Fatal("expected invalid pipeline declaration to fail ValidatePipelineDir")
	}

	dupDir := t.TempDir()
	dupBody := `pipeline(name = "same", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`
	if err := os.WriteFile(filepath.Join(dupDir, "a.star"), []byte(dupBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir, "b.star"), []byte(dupBody), 0o644); err != nil {
		t.Fatal(err)
	}
	err = botgate.ValidatePipelineDir(dupDir)
	if err == nil || !strings.Contains(err.Error(), "duplicate pipeline") {
		t.Fatalf("expected duplicate pipeline error, got %v", err)
	}
}
