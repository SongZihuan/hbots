package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hook"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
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
		if err != nil {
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
		if err != nil {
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
			if err != nil {
				t.Fatalf("Serve err = %v, want nil on clean cancel/deadline", err)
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

func TestHaltWaitsForKernelAndStoresClosed(t *testing.T) {
	home := t.TempDir()
	if err := Init(home); err != nil {
		t.Fatalf("Init: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	const pingPipeline = `pipeline(name = "cron.ping", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
	if err := os.WriteFile(filepath.Join(home, "pipelines", "cron.ping.star"), []byte(pingPipeline), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	cfg.Cron.Jobs = []config.CronJob{{
		Name:      "hold-shutdown",
		Interval:  time.Hour,
		Immediate: true,
		Payload:   map[string]any{"pipeline": "cron.ping"},
	}}

	var (
		eventsMu sync.Mutex
		events   []string
	)
	record := func(ev string) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}
	snapshot := func() []string {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		return slices.Clone(events)
	}

	jobStarted := make(chan context.Context, 1)
	allowJobFinish := make(chan struct{})
	origCronRunner := cronJobRunner
	cronJobRunner = func(a *App, ctx context.Context, job cron.JobSpec) error {
		jobStarted <- ctx
		<-allowJobFinish
		err := a.runJob(ctx, job)
		record("kernel_job_done")
		return err
	}
	t.Cleanup(func() { cronJobRunner = origCronRunner })

	storesClosing := make(chan struct{}, 1)
	allowStoresClose := make(chan struct{})
	origCloseOpened := closeOpenedStores
	closeOpenedStores = func(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
		storesClosing <- struct{}{}
		<-allowStoresClose
		err := origCloseOpened(cronSvc, tickets, inbox, store, users)
		record("stores_closed")
		if _, statErr := os.Stat(SocketPath(home)); statErr != nil {
			t.Errorf("control.sock removed before stores finished closing: %v", statErr)
		}
		return err
	}
	t.Cleanup(func() { closeOpenedStores = origCloseOpened })

	hosted, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- hosted.ServeWithOptions(ctx, ServeOptions{
			SocketPath: SocketPath(home),
			Home:       home,
		})
	}()

	var jobCtx context.Context
	select {
	case jobCtx = <-jobStarted:
	case err := <-serveErrCh:
		t.Fatalf("Serve exited before cron job started: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for immediate cron job to start")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		st, pErr := Probe(context.Background(), home)
		if pErr == nil && st.State == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not report running: st=%+v err=%v", st, pErr)
		}
		time.Sleep(15 * time.Millisecond)
	}

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}

	haltErrCh := make(chan error, 1)
	go func() {
		haltErrCh <- Halt(context.Background(), home)
	}()

	select {
	case <-jobCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for kernel shutdown to begin after Halt")
	}

	// 接入层已停、内核仍在收尾：HTTP 端口应已关闭，control.sock 仍存在且状态为 stopping，Halt 不得提前返回。
	if conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatal("HTTP listener still accepting connections during kernel shutdown")
	}
	if _, err := os.Stat(SocketPath(home)); err != nil {
		t.Fatalf("control.sock removed while kernel is still shutting down: %v", err)
	}
	if st, err := Probe(context.Background(), home); err != nil || st.State != "stopping" {
		t.Fatalf("Probe during kernel shutdown = %+v, %v; want state=stopping", st, err)
	}
	if hosted.Gate() == nil || hosted.Auth() == nil {
		t.Fatal("kernel and stores must remain open before shutdown finishes")
	}
	select {
	case err := <-haltErrCh:
		t.Fatalf("Halt returned before kernel finished stopping: %v", err)
	case <-time.After(80 * time.Millisecond):
	}

	close(allowJobFinish)
	select {
	case <-storesClosing:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stores to start closing")
	}

	if st, err := Probe(context.Background(), home); err != nil || st.State != "stopping" {
		t.Fatalf("Probe during store close = %+v, %v; want state=stopping", st, err)
	}
	select {
	case err := <-haltErrCh:
		t.Fatalf("Halt returned before stores finished closing: %v", err)
	case <-time.After(80 * time.Millisecond):
	}

	close(allowStoresClose)
	select {
	case err := <-haltErrCh:
		if err != nil {
			t.Fatalf("Halt: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Halt did not return after stores closed")
	}
	record("halt_returned")

	wantEvents := []string{"kernel_job_done", "stores_closed", "halt_returned"}
	if got := snapshot(); !slices.Equal(got, wantEvents) {
		t.Fatalf("shutdown event order = %v, want %v", got, wantEvents)
	}
	if hosted.Gate() != nil || hosted.Kernel() != nil || hosted.Auth() != nil ||
		hosted.Secrets() != nil || hosted.Notify() != nil || hosted.Tickets() != nil ||
		hosted.Cron() != nil || hosted.Running() {
		t.Fatal("app resources must all be closed and stopped when Halt returns")
	}

	relisten, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("HTTP address still occupied when Halt returned: %v", err)
	}
	_ = relisten.Close()

	select {
	case err := <-serveErrCh:
		if err != nil {
			t.Fatalf("ServeWithOptions: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeWithOptions did not exit after Halt returned")
	}
	if _, err := os.Stat(SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control.sock still present after ServeWithOptions returned: %v", err)
	}
}

func TestRunCancelReturnsShutdownErrorAndCleanExitReturnsNil(t *testing.T) {
	setupHome := func(t *testing.T) string {
		t.Helper()
		home := t.TempDir()
		if err := Init(home); err != nil {
			t.Fatalf("Init: %v", err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
		if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		return home
	}

	waitServerRunning := func(t *testing.T, home string, errCh <-chan error) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case err := <-errCh:
				t.Fatalf("Run exited before running: %v", err)
			default:
			}
			st, err := Probe(context.Background(), home)
			if err == nil && st.State == "running" {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("timed out waiting for server running")
	}

	cases := []struct {
		name        string
		useDeadline bool
		closeErr    error
	}{
		{name: "cancel_clean"},
		{name: "deadline_clean", useDeadline: true},
		{name: "cancel_with_close_error", closeErr: errors.New("store close failed")},
		{name: "deadline_with_close_error", useDeadline: true, closeErr: errors.New("store close failed")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := setupHome(t)
			if tc.closeErr != nil {
				origCloseOpened := closeOpenedStores
				closeOpenedStores = func(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
					return errors.Join(origCloseOpened(cronSvc, tickets, inbox, store, users), tc.closeErr)
				}
				t.Cleanup(func() { closeOpenedStores = origCloseOpened })
			}

			var (
				ctx         context.Context
				trigger     func()
				deadlineCtx *deadlineTriggerContext
			)
			if tc.useDeadline {
				deadlineCtx = newDeadlineTriggerContext(context.Background())
				ctx = deadlineCtx
				trigger = deadlineCtx.expire
			} else {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(context.Background())
				defer cancel()
				trigger = cancel
			}

			errCh := make(chan error, 1)
			go func() {
				errCh <- Run(ctx, home, "")
			}()

			waitServerRunning(t, home, errCh)
			trigger()

			var err error
			select {
			case err = <-errCh:
			case <-time.After(8 * time.Second):
				t.Fatal("Run did not exit after ctx cancellation")
			}

			if tc.closeErr == nil {
				if err != nil {
					t.Fatalf("Run err = %v, want nil on clean cancel", err)
				}
				return
			}
			if !errors.Is(err, tc.closeErr) {
				t.Fatalf("Run err = %v, want error wrapping %v", err, tc.closeErr)
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Run err = %v, must not include context cancellation error", err)
			}
		})
	}
}

func TestStripCancelErr(t *testing.T) {
	realErr := errors.New("plugin close failed")
	wrappedCancel := fmt.Errorf("custom timeout: %w", context.Canceled)

	if got := stripCancelErr(nil, context.Canceled); got != nil {
		t.Fatalf("nil => %v, want nil", got)
	}
	if got := stripCancelErr(context.Canceled, context.Canceled); got != nil {
		t.Fatalf("exact cancel => %v, want nil", got)
	}
	if got := stripCancelErr(errors.Join(context.Canceled, realErr), context.Canceled); !errors.Is(got, realErr) || errors.Is(got, context.Canceled) {
		t.Fatalf("join(cancel, real) => %v, want only realErr", got)
	}
	nested := errors.Join(context.Canceled, errors.Join(context.DeadlineExceeded, realErr))
	if got := stripCancelErr(nested, context.Canceled, context.DeadlineExceeded); !errors.Is(got, realErr) || errors.Is(got, context.Canceled) || errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("nested => %v, want only realErr", got)
	}
	if got := stripCancelErr(wrappedCancel, context.Canceled); !errors.Is(got, wrappedCancel) {
		t.Fatalf("wrappedCancel should be retained, got %v", got)
	}
}
