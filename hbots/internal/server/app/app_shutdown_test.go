package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hook"
)

type shutdownRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f shutdownRoundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func blockingShutdownTransport(started chan<- context.Context, release <-chan struct{}) http.RoundTripper {
	return shutdownRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		started <- req.Context()
		<-release
		return &http.Response{
			Status:     "200 OK",
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Request:    req,
		}, nil
	})
}

func writeShutdownPipeline(t *testing.T, dir, name string) {
	t.Helper()
	source := `pipeline(name = "` + name + `", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.http.request(method = "GET", url = "https://example.com/wait")
`
	if err := os.WriteFile(filepath.Join(dir, name+".star"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
}

func configureBlockingCron(t *testing.T, cfg config.Config) (config.Config, chan context.Context, chan struct{}) {
	t.Helper()
	writeShutdownPipeline(t, cfg.Kernel.PipelinesDir, "cron.ping")
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	cfg.HTTP.Transport = blockingShutdownTransport(started, release)
	cfg.Cron.Jobs = []config.CronJob{{
		Name:      "in-flight-job",
		Interval:  time.Hour,
		Immediate: true,
		Payload:   map[string]any{"pipeline": "cron.ping"},
	}}
	return cfg, started, release
}

func TestStopWaitsForInFlightCronJobBeforeClearingGate(t *testing.T) {
	cfg, jobCtxCh, release := configureBlockingCron(t, testConfig(t))
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveErrCh := make(chan error, 1)
	go func() { serveErrCh <- hosted.ServeWithOptions(ctx, app.ServeOptions{DisableHTTP: true}) }()

	var jobCtx context.Context
	select {
	case jobCtx = <-jobCtxCh:
	case err := <-serveErrCh:
		t.Fatalf("Serve exited before cron job started: %v", err)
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

	unblock()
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
	hosted, err := app.New(testConfig(t))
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
	go func() { done <- hosted.ServeWithOptions(ctx, app.ServeOptions{DisableHTTP: true}) }()
	select {
	case <-hosted.Ready():
	case err := <-done:
		t.Fatalf("Serve exited before Ready: %v", err)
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
		cfg := testConfig(t)
		writeShutdownPipeline(t, cfg.Kernel.PipelinesDir, "hook.ping")
		const echoPipeline = `pipeline(name = "hook.echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"text": inputs.get("text", "")}
`
		if err := os.WriteFile(filepath.Join(cfg.Kernel.PipelinesDir, "hook.echo.star"), []byte(echoPipeline), 0o644); err != nil {
			t.Fatal(err)
		}

		hookCtxCh := make(chan context.Context, 1)
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		cfg.HTTP.Transport = blockingShutdownTransport(hookCtxCh, release)
		cfg.Hook = hook.Config{
			DBPath: filepath.Join(filepath.Dir(cfg.Cron.DBPath), "hook.db"),
			Endpoints: []hook.Endpoint{{
				Name:         "demo",
				SecretHeader: "X-Hook-Secret",
				SecretName:   "hook_secret",
				DedupPath:    "id",
				Pipeline:     "hook.ping",
			}},
		}

		hosted, err := app.New(cfg)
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
		go func() { serveErrCh <- hosted.ServeWithOptions(serveCtx, app.ServeOptions{DisableHTTP: true}) }()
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
			t.Fatalf("first hook status = %d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var hookCtx context.Context
		select {
		case hookCtx = <-hookCtxCh:
		case err := <-serveErrCh:
			t.Fatalf("Serve exited before hook worker started: %v", err)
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

		unblock()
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

	t.Run("cancel_ctx", func(t *testing.T) { runCase(t, false) })
	t.Run("deadline_ctx", func(t *testing.T) { runCase(t, true) })
}

func waitLocalServerRunning(t *testing.T, home string, serveErrCh <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-serveErrCh:
			t.Fatalf("ServeWithOptions exited before running: %v", err)
		default:
		}
		if st, err := app.Probe(context.Background(), home); err == nil && st.State == "running" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for server running")
}

func rawUnixRequest(t *testing.T, socketPath, method, path, body string) (status int, headers http.Header, raw []byte) {
	t.Helper()
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		}},
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, "http://localipc"+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err = io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

func TestHaltWaitsForKernelAndStoresClosed(t *testing.T) {
	home := startHome(t)
	cfg, err := config.LoadFile(app.ConfigPath(home, ""))
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	cfg, jobStarted, release := configureBlockingCron(t, cfg)
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	addr := cfg.Server.HTTP.Addr

	hosted, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- hosted.ServeWithOptions(ctx, app.ServeOptions{
			SocketPath: app.SocketPath(home),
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
	waitLocalServerRunning(t, home, serveErrCh)

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}

	haltErrCh := make(chan error, 1)
	go func() { haltErrCh <- app.Halt(context.Background(), home) }()
	select {
	case <-jobCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for kernel shutdown to begin after Halt")
	}

	// The ingress listener closes first; the control socket and kernel remain available while cron drains.
	if conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatal("HTTP listener still accepting connections during kernel shutdown")
	}
	if _, err := os.Stat(app.SocketPath(home)); err != nil {
		t.Fatalf("control.sock removed while kernel is still shutting down: %v", err)
	}
	if st, err := app.Probe(context.Background(), home); err != nil || st.State != "stopping" {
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

	unblock()
	select {
	case err := <-haltErrCh:
		if err != nil {
			t.Fatalf("Halt: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Halt did not return after kernel and stores closed")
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
	if _, err := os.Stat(app.SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control.sock still present after ServeWithOptions returned: %v", err)
	}
}

func TestControlPairRejectedDuringStopping(t *testing.T) {
	for _, tc := range []struct {
		name      string
		viaCancel bool
	}{
		{name: "via_control_stop"},
		{name: "via_ctx_cancel", viaCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := startHome(t)
			cfg, err := config.LoadFile(app.ConfigPath(home, ""))
			if err != nil {
				t.Fatalf("LoadFile: %v", err)
			}
			cfg, jobStarted, release := configureBlockingCron(t, cfg)
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()

			hosted, err := app.New(cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			serveErrCh := make(chan error, 1)
			go func() {
				serveErrCh <- hosted.ServeWithOptions(ctx, app.ServeOptions{
					SocketPath: app.SocketPath(home),
					Home:       home,
				})
			}()
			var jobCtx context.Context
			select {
			case jobCtx = <-jobStarted:
			case err := <-serveErrCh:
				t.Fatalf("ServeWithOptions exited early: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for cron job to start")
			}
			waitLocalServerRunning(t, home, serveErrCh)
			if issued, err := app.Pair(context.Background(), home, app.PairRequest{}); err != nil || len(issued.Code) != 64 {
				t.Fatalf("Pair while running = %+v, %v", issued, err)
			}

			if tc.viaCancel {
				cancel()
			} else {
				stopCode, _, stopRaw := rawUnixRequest(t, app.SocketPath(home), http.MethodPost, "/stop", "")
				if stopCode != http.StatusOK {
					t.Fatalf("POST /stop = %d %s, want 200", stopCode, stopRaw)
				}
			}
			select {
			case <-jobCtx.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for stopping state")
			}

			status, headers, raw := rawUnixRequest(t, app.SocketPath(home), http.MethodPost, "/pair", `{}`)
			if status != http.StatusServiceUnavailable {
				t.Fatalf("POST /pair status = %d body=%s, want 503", status, raw)
			}
			if got := headers.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("POST /pair Cache-Control = %q, want no-store", got)
			}
			var errBody commonopsapi.ErrorResponse
			if err := json.Unmarshal(raw, &errBody); err != nil || errBody.Error != "服务正在停止" {
				t.Fatalf("POST /pair body = %s err=%v, want 服务正在停止", raw, err)
			}
			if _, err := app.Pair(context.Background(), home, app.PairRequest{}); err == nil || err.Error() != "服务正在停止" {
				t.Fatalf("Pair() err = %v, want 服务正在停止", err)
			}
			stCode, _, stRaw := rawUnixRequest(t, app.SocketPath(home), http.MethodGet, "/status", "")
			if stCode != http.StatusOK {
				t.Fatalf("GET /status status = %d body=%s, want 200", stCode, stRaw)
			}
			var st app.Status
			if err := json.Unmarshal(stRaw, &st); err != nil || st.State != "stopping" {
				t.Fatalf("GET /status body = %s err=%v, want state=stopping", stRaw, err)
			}
			stopCode, _, stopRaw := rawUnixRequest(t, app.SocketPath(home), http.MethodPost, "/stop", "")
			var stopResp map[string]bool
			if stopCode != http.StatusOK || json.Unmarshal(stopRaw, &stopResp) != nil || !stopResp["ok"] {
				t.Fatalf("POST /stop = %d %s, want 200 ok=true", stopCode, stopRaw)
			}

			unblock()
			select {
			case err := <-serveErrCh:
				if err != nil {
					t.Fatalf("ServeWithOptions: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("ServeWithOptions did not exit after releasing cron job")
			}
		})
	}
}

func TestRunCancelAndDeadlineReturnNil(t *testing.T) {
	for _, tc := range []struct {
		name        string
		useDeadline bool
	}{
		{name: "cancel"},
		{name: "deadline", useDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := startHome(t)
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
			go func() { errCh <- app.Run(ctx, home, "") }()
			waitLocalServerRunning(t, home, errCh)
			trigger()
			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("Run err = %v, want nil on clean cancellation", err)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("Run did not exit after context cancellation")
			}
		})
	}
}
