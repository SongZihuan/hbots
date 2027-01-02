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

// deadlineTriggerContext 在测试中确定性地触发 context.DeadlineExceeded，避免固定超时带来的抖动。
type deadlineTriggerContext struct {
	context.Context
	deadline time.Time
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	err      error
}

// newDeadlineTriggerContext 构造一个初始未过期且可在任意时刻手动触发超时的测试上下文。
func newDeadlineTriggerContext(parent context.Context) *deadlineTriggerContext {
	return &deadlineTriggerContext{
		Context:  parent,
		deadline: time.Now().Add(time.Minute),
		done:     make(chan struct{}),
	}
}

// Deadline 返回预置的截止时间。
func (c *deadlineTriggerContext) Deadline() (time.Time, bool) {
	return c.deadline, true
}

// Done 返回在触发超时后关闭的通道。
func (c *deadlineTriggerContext) Done() <-chan struct{} {
	return c.done
}

// Err 返回当前上下文的结束错误。
func (c *deadlineTriggerContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// expire 将上下文标记为 context.DeadlineExceeded 并关闭 Done 通道。
func (c *deadlineTriggerContext) expire() {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = context.DeadlineExceeded
		c.mu.Unlock()
		close(c.done)
	})
}

func TestStopWaitsForInFlightHookBeforeStoppingKernel(t *testing.T) {
	type shutdownMode int
	const (
		modeDirectStop shutdownMode = iota
		modeCancelStartCtx
		modeDeadlineStartCtx
	)

	runCase := func(t *testing.T, mode shutdownMode) {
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
			startCtx    context.Context
			startCancel context.CancelFunc
			deadlineCtx *deadlineTriggerContext
		)
		if mode == modeDeadlineStartCtx {
			deadlineCtx = newDeadlineTriggerContext(context.Background())
			startCtx = deadlineCtx
			startCancel = func() {}
		} else {
			startCtx, startCancel = context.WithCancel(context.Background())
		}
		defer startCancel()
		startErrCh := make(chan error, 1)
		go func() { startErrCh <- hosted.Start(startCtx) }()

		select {
		case <-hosted.Ready():
		case err := <-startErrCh:
			t.Fatalf("Start exited before Ready: %v", err)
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

		var stopErrCh chan error
		switch mode {
		case modeCancelStartCtx:
			startCancel()
		case modeDeadlineStartCtx:
			deadlineCtx.expire()
		default:
			stopErrCh = make(chan error, 1)
			go func() { stopErrCh <- hosted.Stop(context.Background()) }()
		}

		// 等待 hook 服务进入关闭排空阶段。
		select {
		case <-hookCtx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for hook worker context cancellation")
		}

		// 排空期间必须拒绝新的 hook 请求。
		if rec := postHook("evt-2"); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("hook request during drain status = %d, want 503", rec.Code)
		}

		// 排空期间内核仍必须保持运行，Start/Stop 尚未返回。
		select {
		case err := <-startErrCh:
			t.Fatalf("Start returned before in-flight hook finished: %v", err)
		default:
		}
		if stopErrCh != nil {
			select {
			case err := <-stopErrCh:
				t.Fatalf("Stop returned before in-flight hook finished: %v", err)
			default:
			}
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

		if stopErrCh != nil {
			select {
			case err := <-stopErrCh:
				if err != nil {
					t.Fatalf("Stop: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Stop did not return after in-flight hook finished")
			}
		}

		select {
		case err := <-startErrCh:
			if mode == modeDeadlineStartCtx {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Start err = %v, want context.DeadlineExceeded", err)
				}
				if errors.Is(err, context.Canceled) {
					t.Fatalf("Start err = %v, must not be context.Canceled", err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("Start err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Start did not return after hook drained")
		}

		if stopErrCh == nil {
			if err := hosted.Stop(context.Background()); err != nil {
				t.Fatalf("Stop after Start ctx cancel: %v", err)
			}
		}
		if hosted.Gate() != nil || hosted.Kernel() != nil {
			t.Fatal("Gate/Kernel must be nil after Stop completes")
		}
	}

	t.Run("direct_stop", func(t *testing.T) {
		runCase(t, modeDirectStop)
	})
	t.Run("cancel_start_ctx_before_stop", func(t *testing.T) {
		runCase(t, modeCancelStartCtx)
	})
	t.Run("deadline_start_ctx_before_stop", func(t *testing.T) {
		runCase(t, modeDeadlineStartCtx)
	})
}
