package e2e_test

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

type failPlugin struct{}

func (failPlugin) Name() string { return "fail" }

func (failPlugin) Register(contract.Registrar) error {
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

type restartLifecyclePlugin struct {
	name    string
	opened  atomic.Bool
	started chan struct{}
	closed  atomic.Int32
}

func newRestartLifecyclePlugin(name string) *restartLifecyclePlugin {
	return &restartLifecyclePlugin{
		name:    name,
		started: make(chan struct{}),
	}
}

func (p *restartLifecyclePlugin) Name() string { return p.name }

func (p *restartLifecyclePlugin) Register(r contract.Registrar) error {
	p.opened.Store(true)
	r.AddBackground(p.name+"-lifecycle", func(ctx context.Context, _ contract.Host) error {
		close(p.started)
		<-ctx.Done()
		p.closed.Add(1)
		return nil
	})
	return nil
}

func TestServeMountFailureDoesNotBlockOrCreateDB(t *testing.T) {
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")

	plug := &closerPlugin{name: "before-fail"}
	inst, err := botgate.New(botgate.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, botgate.WithPlugin(plug), botgate.WithPlugin(failPlugin{}))
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	if plug.opened.Load() {
		t.Fatal("botgate.New must not invoke plugin Register")
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("botgate.db must not be created by New, got %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- inst.Serve(context.Background()) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected Serve to fail when plugin registration fails")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve cleanup blocked after plugin mount failure")
	}
	if !plug.opened.Load() || !plug.closed.Load() {
		t.Fatalf("expected closer plugin closed on mount failure, opened=%v closed=%v",
			plug.opened.Load(), plug.closed.Load())
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("botgate.db must not be created on mount failure, got %v", err)
	}
	if _, err := os.Stat(wfDBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workflows.db must not be created on mount failure, got %v", err)
	}
}

func TestServeWithCanceledContextReleasesCleanly(t *testing.T) {
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plug := newRestartLifecyclePlugin("canceled")
	inst, err := botgate.New(botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, botgate.WithPlugin(plug))
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := inst.Serve(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve with canceled context = %v, want context.Canceled", err)
	}
	if plug.opened.Load() {
		t.Fatalf("plugin must not be mounted when Serve ctx is already canceled")
	}
	if _, err := inst.ListPipelines(context.Background()); !errors.Is(err, botgate.ErrInvalidState) {
		t.Fatalf("ListPipelines after canceled Serve = %v, want ErrInvalidState", err)
	}
}

func TestRestartClosesPluginBackgroundsBeforeReboot(t *testing.T) {
	tmp := t.TempDir()
	cfg := botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    filepath.Join(tmp, "pipelines"),
	}
	if err := os.MkdirAll(cfg.PipelinesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	p1 := newRestartLifecyclePlugin("store-a")
	_, cleanup1 := bootInstance(t, cfg, p1)
	select {
	case <-p1.started:
	case <-time.After(2 * time.Second):
		cleanup1()
		t.Fatal("first plugin background did not start")
	}
	cleanup1()
	if p1.closed.Load() != 1 {
		t.Fatalf("expected first plugin background to close before reboot, got %d", p1.closed.Load())
	}

	p2 := newRestartLifecyclePlugin("store-a")
	_, cleanup2 := bootInstance(t, cfg, p2)
	select {
	case <-p2.started:
	case <-time.After(2 * time.Second):
		cleanup2()
		t.Fatal("second plugin background did not start")
	}
	cleanup2()
	if p2.closed.Load() != 1 {
		t.Fatalf("expected second plugin background to close, got %d", p2.closed.Load())
	}
}
