package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/cron"
)

func TestStopWaitsForInFlightCronJobBeforeClearingGate(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const pingPipeline = `pipeline(name = "cron.ping", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
	if err := os.WriteFile(filepath.Join(pipeDir, "cron.ping.star"), []byte(pingPipeline), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Kernel: KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    pipeDir,
		},
		Auth:   AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron: CronConfig{
			DBPath: filepath.Join(dir, "cron.db"),
			Jobs: []CronJob{{
				Name:      "in-flight-job",
				Interval:  time.Hour,
				Immediate: true,
				Payload:   map[string]any{"pipeline": "cron.ping"},
			}},
		},
	}

	jobCtxCh := make(chan context.Context, 1)
	allowRunJob := make(chan struct{})
	gateDuringShutdown := make(chan bool, 1)
	jobErrCh := make(chan error, 1)

	origRunner := cronJobRunner
	cronJobRunner = func(a *App, ctx context.Context, job cron.JobSpec) error {
		jobCtxCh <- ctx
		<-allowRunJob
		gateDuringShutdown <- (a.Gate() != nil)
		err := a.runJob(ctx, job)
		jobErrCh <- err
		return err
	}
	t.Cleanup(func() { cronJobRunner = origRunner })

	hosted, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	startErrCh := make(chan error, 1)
	go func() { startErrCh <- hosted.Start(context.Background()) }()

	var jobCtx context.Context
	select {
	case jobCtx = <-jobCtxCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for immediate cron job to start")
	}

	stopErrCh := make(chan error, 1)
	go func() { stopErrCh <- hosted.Stop(context.Background()) }()

	// Wait until Stop has cancelled the supervised run context (cron is now draining).
	select {
	case <-jobCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Stop to cancel cron run context")
	}

	select {
	case err := <-stopErrCh:
		t.Fatalf("Stop returned before in-flight cron job finished: %v", err)
	default:
	}

	if hosted.Gate() == nil || hosted.Kernel() == nil {
		t.Fatal("Gate/Kernel must remain available while cron in-flight job is still running")
	}

	close(allowRunJob)

	select {
	case hadGate := <-gateDuringShutdown:
		if !hadGate {
			t.Fatal("in-flight cron job saw nil Gate during shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight cron job to observe Gate")
	}

	select {
	case err := <-jobErrCh:
		if err != nil {
			t.Fatalf("in-flight cron job failed during shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight cron job to finish")
	}

	select {
	case err := <-stopErrCh:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after in-flight cron job finished")
	}

	select {
	case err := <-startErrCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after Stop")
	}

	if hosted.Gate() != nil || hosted.Kernel() != nil {
		t.Fatal("Gate/Kernel must be nil after Stop completes")
	}
}

func TestReadyAndRunningLifecycle(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Kernel: KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    pipeDir,
		},
		Auth:   AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron:   CronConfig{DBPath: filepath.Join(dir, "cron.db")},
	}

	hosted, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if hosted.Running() {
		t.Fatal("Running must be false before Start")
	}
	select {
	case <-hosted.Ready():
		t.Fatal("Ready must not be closed before Start")
	default:
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hosted.Start(ctx) }()

	select {
	case <-hosted.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("Ready did not close after Start")
	}
	if !hosted.Running() {
		t.Fatal("Running must be true once Ready is closed")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
	if hosted.Running() {
		t.Fatal("Running must be false after Start returns")
	}
	if err := hosted.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if hosted.Ready() != nil {
		t.Fatal("Ready must be nil after Stop")
	}
}
