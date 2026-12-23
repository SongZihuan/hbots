package botgate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/workflow"
)

func TestReadyClosesOnlyAfterWorkflowStarts(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inst, err := New(Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    pipeDir,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	entered := make(chan struct{})
	allow := make(chan struct{})
	origStart := startWorkflow
	startWorkflow = func(w *workflow.Runner, ctx context.Context) error {
		close(entered)
		<-allow
		return origStart(w, ctx)
	}
	t.Cleanup(func() { startWorkflow = origStart })

	select {
	case <-inst.Ready():
		t.Fatal("Ready must not be closed before Run")
	default:
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for workflow.Start to be called")
	}

	// Instance state is already stateRunning, but workflow.Start has not completed yet.
	select {
	case <-inst.Ready():
		t.Fatal("Ready closed before workflow.Start completed")
	default:
	}

	close(allow)

	select {
	case <-inst.Ready():
	case <-time.After(3 * time.Second):
		t.Fatal("Ready did not close after workflow.Start completed")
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

func TestReadyStaysOpenWhenWorkflowStartFails(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inst, err := New(Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    pipeDir,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	boom := errors.New("workflow start boom")
	origStart := startWorkflow
	startWorkflow = func(*workflow.Runner, context.Context) error {
		return boom
	}
	t.Cleanup(func() { startWorkflow = origStart })

	err = inst.Run(context.Background())
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "start workflow worker") {
		t.Fatalf("Run err = %v, want wrapped %v", err, boom)
	}

	select {
	case <-inst.Ready():
		t.Fatal("Ready must remain open when workflow.Start fails")
	default:
	}
}
