package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hook"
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

	cfg := config.Config{
		Kernel: config.KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    pipeDir,
		},
		Auth:   config.AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: config.SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: config.TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: config.NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron: config.CronConfig{
			DBPath: filepath.Join(dir, "cron.db"),
			Jobs: []config.CronJob{{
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

	ctx, cancel := context.WithCancel(context.Background())
	serveErrCh := make(chan error, 1)
	go func() { serveErrCh <- hosted.ServeWithOptions(ctx, ServeOptions{DisableHTTP: true}) }()

	var jobCtx context.Context
	select {
	case jobCtx = <-jobCtxCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for immediate cron job to start")
	}

	cancel()

	select {
	case <-jobCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Serve cancel to cancel cron run context")
	}

	select {
	case err := <-serveErrCh:
		t.Fatalf("Serve returned before in-flight cron job finished: %v", err)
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
	case err := <-serveErrCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after in-flight cron job finished")
	}

	if hosted.Gate() != nil || hosted.Kernel() != nil {
		t.Fatal("Gate/Kernel must be nil after Serve completes")
	}
}

func TestReadyAndRunningLifecycle(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Kernel: config.KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    pipeDir,
		},
		Auth:   config.AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: config.SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: config.TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: config.NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron:   config.CronConfig{DBPath: filepath.Join(dir, "cron.db")},
	}

	hosted, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if hosted.Running() {
		t.Fatal("Running must be false before Serve")
	}
	select {
	case <-hosted.Ready():
		t.Fatal("Ready must not be closed before Serve")
	default:
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hosted.ServeWithOptions(ctx, ServeOptions{DisableHTTP: true}) }()

	select {
	case <-hosted.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("Ready did not close after Serve")
	}
	if !hosted.Running() {
		t.Fatal("Running must be true once Ready is closed")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	if hosted.Running() {
		t.Fatal("Running must be false after Serve returns")
	}
	if hosted.Ready() != nil {
		t.Fatal("Ready must be nil after Serve returns")
	}
}

type deadlineTriggerContext struct {
	context.Context
	deadline time.Time
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	err      error
}

func newDeadlineTriggerContext(parent context.Context) *deadlineTriggerContext {
	return &deadlineTriggerContext{
		Context:  parent,
		deadline: time.Now().Add(time.Minute),
		done:     make(chan struct{}),
	}
}

func (c *deadlineTriggerContext) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *deadlineTriggerContext) Done() <-chan struct{}       { return c.done }
func (c *deadlineTriggerContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
func (c *deadlineTriggerContext) expire() {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = context.DeadlineExceeded
		c.mu.Unlock()
		close(c.done)
	})
}

func TestServeDrainsInFlightHookBeforeStoppingKernel(t *testing.T) {
	runCase := func(t *testing.T, useDeadline bool) {
		t.Helper()
		dir := t.TempDir()
		pipeDir := filepath.Join(dir, "pipelines")
		if err := os.MkdirAll(pipeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		const pingPipeline = `pipeline(name = "hook.ping", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
		const echoPipeline = `pipeline(name = "hook.echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"text": inputs.get("text", "")}
`
		if err := os.WriteFile(filepath.Join(pipeDir, "hook.ping.star"), []byte(pingPipeline), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pipeDir, "hook.echo.star"), []byte(echoPipeline), 0o644); err != nil {
			t.Fatal(err)
		}

		cfg := config.Config{
			Kernel: config.KernelConfig{
				DBPath:          filepath.Join(dir, "botgate.db"),
				WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
				PipelinesDir:    pipeDir,
			},
			Auth:   config.AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
			Secret: config.SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
			Ticket: config.TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
			Notify: config.NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
			Cron:   config.CronConfig{DBPath: filepath.Join(dir, "cron.db")},
			Hook: hook.Config{
				DBPath: filepath.Join(dir, "hook.db"),
				Endpoints: []hook.Endpoint{{
					Name:         "demo",
					SecretHeader: "X-Hook-Secret",
					SecretName:   "hook_secret",
					DedupPath:    "id",
					Pipeline:     "hook.ping",
				}},
			},
		}

		hookCtxCh := make(chan context.Context, 1)
		allowRunHook := make(chan struct{})
		hookErrCh := make(chan error, 1)

		origRunner := hookRunner
		hookRunner = func(a *App, ctx context.Context, pipeline string, inputs map[string]any) error {
			hookCtxCh <- ctx
			<-allowRunHook
			err := a.runHook(ctx, pipeline, inputs)
			hookErrCh <- err
			return err
		}
		t.Cleanup(func() { hookRunner = origRunner })

		hosted, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := hosted.Secrets().Set("hook_secret", "top-secret"); err != nil {
			t.Fatalf("Set hook_secret: %v", err)
		}

		var (
			serveCtx    context.Context
			serveCancel context.CancelFunc
			deadlineCtx *deadlineTriggerContext
		)
		if useDeadline {
			deadlineCtx = newDeadlineTriggerContext(context.Background())
			serveCtx = deadlineCtx
			serveCancel = func() {}
		} else {
			serveCtx, serveCancel = context.WithCancel(context.Background())
		}
		defer serveCancel()

		serveErrCh := make(chan error, 1)
		go func() { serveErrCh <- hosted.ServeWithOptions(serveCtx, ServeOptions{DisableHTTP: true}) }()

		select {
		case <-hosted.Ready():
		case err := <-serveErrCh:
			t.Fatalf("Serve exited before Ready: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for app Ready")
		}

		postHook := func(id string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/v1/hooks/demo", strings.NewReader(`{"id":"`+id+`"}`))
			req.Header.Set("X-Hook-Secret", "top-secret")
			rec := httptest.NewRecorder()
			hosted.HookHandler().ServeHTTP(rec, req)
			return rec
		}

		if rec := postHook("evt-1"); rec.Code != http.StatusOK {
			t.Fatalf("first hook status = %d, want 200", rec.Code)
		}

		var hookCtx context.Context
		select {
		case hookCtx = <-hookCtxCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for hook worker to start")
		}

		if useDeadline {
			deadlineCtx.expire()
		} else {
			serveCancel()
		}

		select {
		case <-hookCtx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for hook worker context cancellation")
		}

		if rec := postHook("evt-2"); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("hook request during drain status = %d, want 503", rec.Code)
		}

		select {
		case err := <-serveErrCh:
			t.Fatalf("Serve returned before in-flight hook finished: %v", err)
		default:
		}

		res, err := hosted.Gate().Command(context.Background(), botgate.ExecuteRequest{
			PipelineName: "hook.echo",
			Inputs:       map[string]any{"text": "still-alive"},
		})
		if err != nil || res.Output["text"] != "still-alive" {
			t.Fatalf("kernel Command during hook drain = %+v, %v", res, err)
		}

		close(allowRunHook)

		select {
		case err := <-hookErrCh:
			if err != nil {
				t.Fatalf("in-flight hook failed during drain: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for in-flight hook to finish")
		}

		select {
		case err := <-serveErrCh:
			if useDeadline {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Serve err = %v, want context.DeadlineExceeded", err)
				}
				if errors.Is(err, context.Canceled) {
					t.Fatalf("Serve err = %v, must not be context.Canceled", err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("Serve err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not return after hook drained")
		}

		if hosted.Gate() != nil || hosted.Kernel() != nil {
			t.Fatal("Gate/Kernel must be nil after Serve completes")
		}
	}

	t.Run("cancel_ctx", func(t *testing.T) {
		runCase(t, false)
	})
	t.Run("deadline_ctx", func(t *testing.T) {
		runCase(t, true)
	})
}
