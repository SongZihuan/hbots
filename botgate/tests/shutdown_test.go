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

type restartLifecyclePlugin struct {
	name    string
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
	r.AddBackground(p.name+"-lifecycle", func(ctx context.Context, _ contract.Host) error {
		close(p.started)
		<-ctx.Done()
		p.closed.Add(1)
		return nil
	})
	return nil
}

func TestNewMountFailureDoesNotBlockOrCreateDB(t *testing.T) {
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")

	done := make(chan error, 1)
	go func() {
		_, err := botgate.New(botgate.Config{
			DBPath:          dbPath,
			WorkflowsDBPath: wfDBPath,
			PipelinesDir:    pipeDir,
		}, botgate.WithPlugin(failPlugin{}))
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected botgate.New to fail when plugin registration fails")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("botgate.New cleanup blocked after plugin mount failure")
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
	inst, err := botgate.New(botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	})
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := inst.Serve(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve with canceled context = %v, want context.Canceled", err)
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
