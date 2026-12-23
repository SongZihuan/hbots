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
	name   string
	closed atomic.Int32
}

func (p *restartLifecyclePlugin) Name() string { return p.name }

func (p *restartLifecyclePlugin) Register(r contract.Registrar) error {
	r.AddBackground(p.name+"-lifecycle", func(ctx context.Context, _ contract.Host) error {
		<-ctx.Done()
		p.closed.Add(1)
		return nil
	})
	return nil
}

func TestInstanceCloseWithoutRunReturnsPromptly(t *testing.T) {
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

	done := make(chan error, 1)
	go func() { done <- inst.Close() }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked when workflow worker was never started")
	}
}

func TestNewMountFailureDoesNotBlockClose(t *testing.T) {
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := botgate.New(botgate.Config{
			DBPath:          filepath.Join(tmp, "botgate.db"),
			WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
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

	p1 := &restartLifecyclePlugin{name: "store-a"}
	_, cleanup1 := bootInstance(t, cfg, p1)
	cleanup1()
	if p1.closed.Load() != 1 {
		t.Fatalf("expected first plugin background to close before reboot, got %d", p1.closed.Load())
	}

	p2 := &restartLifecyclePlugin{name: "store-a"}
	_, cleanup2 := bootInstance(t, cfg, p2)
	cleanup2()
	if p2.closed.Load() != 1 {
		t.Fatalf("expected second plugin background to close, got %d", p2.closed.Load())
	}
}
