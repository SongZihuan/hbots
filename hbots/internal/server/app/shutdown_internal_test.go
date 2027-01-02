package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

type fakeClockContext struct {
	context.Context
	mu       sync.Mutex
	base     time.Time
	now      time.Time
	deadline time.Time
	done     chan struct{}
	once     sync.Once
	err      error
}

func newFakeClockContext(budget time.Duration) *fakeClockContext {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	return &fakeClockContext{
		Context:  context.Background(),
		base:     base,
		now:      base,
		deadline: base.Add(budget),
		done:     make(chan struct{}),
	}
}

func (c *fakeClockContext) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *fakeClockContext) Done() <-chan struct{}       { return c.done }
func (c *fakeClockContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
func (c *fakeClockContext) advance(d time.Duration) (elapsed time.Duration, expired bool) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	elapsed = c.now.Sub(c.base)
	if !c.now.Before(c.deadline) && c.err == nil {
		c.err = context.DeadlineExceeded
		c.once.Do(func() { close(c.done) })
	}
	expired = c.err != nil
	c.mu.Unlock()
	return elapsed, expired
}

func setupTestServerHome(t *testing.T, extraConfig string) (home string, cfg config.Config) {
	t.Helper()
	home = t.TempDir()
	if err := Init(home); err != nil {
		t.Fatalf("Init: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n" + extraConfig
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	return home, cfg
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
		if st, err := Probe(context.Background(), home); err == nil && st.State == "running" {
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
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			},
		},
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

func TestHaltSucceedsPast30SecondsWithinBudget(t *testing.T) {
	t.Run("within_budget_over_30s", func(t *testing.T) {
		home, cfg := setupTestServerHome(t, "    shutdown_timeout: 40s\n")
		const budget = 60 * time.Second

		storesClosing := make(chan struct{}, 1)
		allowStoresClose := make(chan struct{})
		var closeOnce sync.Once
		releaseStores := func() { closeOnce.Do(func() { close(allowStoresClose) }) }
		defer releaseStores()

		origCloseOpened := closeOpenedStores
		closeOpenedStores = func(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
			select {
			case storesClosing <- struct{}{}:
			default:
			}
			<-allowStoresClose
			return origCloseOpened(cronSvc, tickets, inbox, store, users)
		}
		t.Cleanup(func() { closeOpenedStores = origCloseOpened })

		clockCtx := newFakeClockContext(budget)
		var simulatedElapsed atomic.Int64
		origHaltWait := haltWait
		haltWait = func(ctx context.Context, _ time.Duration) error {
			if ctx != clockCtx {
				return origHaltWait(ctx, time.Millisecond)
			}
			elapsed, expired := clockCtx.advance(10 * time.Second)
			simulatedElapsed.Store(int64(elapsed))
			if elapsed == 40*time.Second {
				releaseStores()
				// 短暂让出调度，让关闭流程完成并移除 control.sock，避免推进过多虚拟步长。
				time.Sleep(50 * time.Millisecond)
			}
			if expired {
				return ctx.Err()
			}
			return nil
		}
		t.Cleanup(func() { haltWait = origHaltWait })

		hosted, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		serveCtx, serveCancel := context.WithCancel(context.Background())
		defer serveCancel()
		serveErrCh := make(chan error, 1)
		go func() {
			serveErrCh <- hosted.ServeWithOptions(serveCtx, ServeOptions{
				SocketPath: SocketPath(home),
				Home:       home,
			})
		}()
		waitLocalServerRunning(t, home, serveErrCh)

		if err := Halt(clockCtx, home); err != nil {
			t.Fatalf("Halt failed despite finishing at virtual %v within %v budget: %v", time.Duration(simulatedElapsed.Load()), budget, err)
		}
		if got := time.Duration(simulatedElapsed.Load()); got < 40*time.Second {
			t.Fatalf("expected simulated elapsed >= 40s (past old 30s limit), got %v", got)
		}
		select {
		case err := <-serveErrCh:
			if err != nil {
				t.Fatalf("ServeWithOptions: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ServeWithOptions did not exit after Halt returned")
		}
	})

	t.Run("exceeds_budget", func(t *testing.T) {
		home, cfg := setupTestServerHome(t, "    shutdown_timeout: 40s\n")
		const budget = 60 * time.Second

		allowStoresClose := make(chan struct{})
		var closeOnce sync.Once
		releaseStores := func() { closeOnce.Do(func() { close(allowStoresClose) }) }
		defer releaseStores()

		origCloseOpened := closeOpenedStores
		closeOpenedStores = func(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
			<-allowStoresClose
			return origCloseOpened(cronSvc, tickets, inbox, store, users)
		}
		t.Cleanup(func() { closeOpenedStores = origCloseOpened })

		clockCtx := newFakeClockContext(budget)
		origHaltWait := haltWait
		haltWait = func(ctx context.Context, _ time.Duration) error {
			if ctx != clockCtx {
				return origHaltWait(ctx, time.Millisecond)
			}
			if _, expired := clockCtx.advance(10 * time.Second); expired {
				return ctx.Err()
			}
			return nil
		}
		t.Cleanup(func() { haltWait = origHaltWait })

		hosted, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		serveCtx, serveCancel := context.WithCancel(context.Background())
		defer serveCancel()
		serveErrCh := make(chan error, 1)
		go func() {
			serveErrCh <- hosted.ServeWithOptions(serveCtx, ServeOptions{
				SocketPath: SocketPath(home),
				Home:       home,
			})
		}()
		waitLocalServerRunning(t, home, serveErrCh)

		if err := Halt(clockCtx, home); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Halt err = %v, want wrapping context.DeadlineExceeded", err)
		}

		releaseStores()
		select {
		case err := <-serveErrCh:
			if err != nil {
				t.Fatalf("ServeWithOptions: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ServeWithOptions did not exit after releasing stores")
		}
	})
}

func TestBindAuthBeforeIPCStarts(t *testing.T) {
	home, cfg := setupTestServerHome(t, "")

	var (
		mu     sync.Mutex
		events []string
	)
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	snapshot := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}

	bindEntered := make(chan struct{})
	allowBindFinish := make(chan struct{})
	var bindOnce sync.Once
	releaseBind := func() { bindOnce.Do(func() { close(allowBindFinish) }) }
	defer releaseBind()

	origBind := bindPairAuth
	bindPairAuth = func(pm *opsapi.PairManager, svc *auth.Service) {
		if svc != nil {
			record("bind_auth")
			close(bindEntered)
			<-allowBindFinish
		}
		origBind(pm, svc)
	}
	t.Cleanup(func() { bindPairAuth = origBind })

	origStart := startControlIPC
	startControlIPC = func(ipc *localipc.Server) <-chan error {
		record("ipc_start")
		return origStart(ipc)
	}
	t.Cleanup(func() { startControlIPC = origStart })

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

	select {
	case <-bindEntered:
	case err := <-serveErrCh:
		t.Fatalf("ServeWithOptions exited before BindAuth: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for BindAuth")
	}

	// 单实例锁必须已抢占，且 IPC 尚未 Start。
	if _, lockErr := localipc.Listen(localipc.Options{SocketPath: SocketPath(home)}); !errors.Is(lockErr, localipc.ErrAlreadyRunning) {
		t.Fatalf("second localipc.Listen err = %v, want ErrAlreadyRunning", lockErr)
	}
	if got := snapshot(); !slices.Equal(got, []string{"bind_auth"}) {
		t.Fatalf("events while BindAuth blocked = %v, want [bind_auth]", got)
	}

	// 在 BindAuth 完成前发起配对请求，绝不应返回 503「服务未就绪」。
	type pairOutcome struct {
		res PairResult
		err error
	}
	pairCh := make(chan pairOutcome, 1)
	go func() {
		res, pErr := Pair(context.Background(), home, PairRequest{})
		pairCh <- pairOutcome{res: res, err: pErr}
	}()

	select {
	case out := <-pairCh:
		t.Fatalf("Pair returned before BindAuth finished: res=%+v err=%v", out.res, out.err)
	case <-time.After(80 * time.Millisecond):
	}

	releaseBind()

	select {
	case out := <-pairCh:
		if out.err != nil {
			t.Fatalf("Pair after BindAuth: %v", out.err)
		}
		if len(out.res.Code) != 64 {
			t.Fatalf("unexpected pairing code: %+v", out.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Pair to succeed after BindAuth")
	}

	if got := snapshot(); !slices.Equal(got, []string{"bind_auth", "ipc_start"}) {
		t.Fatalf("startup event order = %v, want [bind_auth ipc_start]", got)
	}

	cancel()
	select {
	case err := <-serveErrCh:
		if err != nil {
			t.Fatalf("ServeWithOptions: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeWithOptions did not exit after cancel")
	}
}

func TestControlPairRejectedDuringStopping(t *testing.T) {
	assertStoppingEndpoints := func(t *testing.T, home string, pairCalls *atomic.Int64) {
		t.Helper()
		sock := SocketPath(home)

		status, headers, raw := rawUnixRequest(t, sock, http.MethodPost, "/pair", `{}`)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("POST /pair status = %d body=%s, want 503", status, raw)
		}
		if got := headers.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("POST /pair Cache-Control = %q, want no-store", got)
		}
		var errBody commonopsapi.ErrorResponse
		if err := json.Unmarshal(raw, &errBody); err != nil || errBody.Error != "服务正在停止" {
			t.Fatalf("POST /pair body = %s err=%v, want {\"error\":\"服务正在停止\"}", raw, err)
		}
		if _, err := Pair(context.Background(), home, PairRequest{}); err == nil || err.Error() != "服务正在停止" {
			t.Fatalf("Pair() err = %v, want 服务正在停止", err)
		}
		if got := pairCalls.Load(); got != 1 {
			t.Fatalf("handleControlPair call count = %d, want 1 (must not touch pm/auth during stopping)", got)
		}

		stCode, _, stRaw := rawUnixRequest(t, sock, http.MethodGet, "/status", "")
		if stCode != http.StatusOK {
			t.Fatalf("GET /status status = %d body=%s, want 200", stCode, stRaw)
		}
		var st Status
		if err := json.Unmarshal(stRaw, &st); err != nil || st.State != "stopping" {
			t.Fatalf("GET /status body = %s err=%v, want state=stopping", stRaw, err)
		}

		stopCode, _, stopRaw := rawUnixRequest(t, sock, http.MethodPost, "/stop", "")
		if stopCode != http.StatusOK {
			t.Fatalf("POST /stop status = %d body=%s, want 200", stopCode, stopRaw)
		}
		var stopResp map[string]bool
		if err := json.Unmarshal(stopRaw, &stopResp); err != nil || !stopResp["ok"] {
			t.Fatalf("POST /stop body = %s err=%v, want ok=true", stopRaw, err)
		}
	}

	for _, tc := range []struct {
		name      string
		viaCancel bool
	}{
		{name: "via_control_stop"},
		{name: "via_ctx_cancel", viaCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, cfg := setupTestServerHome(t, "")
			const pingPipeline = `pipeline(name = "cron.ping", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
			if err := os.WriteFile(filepath.Join(home, "pipelines", "cron.ping.star"), []byte(pingPipeline), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg.Cron.Jobs = []config.CronJob{{
				Name:      "hold-shutdown",
				Interval:  time.Hour,
				Immediate: true,
				Payload:   map[string]any{"pipeline": "cron.ping"},
			}}

			var pairCalls atomic.Int64
			origHandlePair := handleControlPair
			handleControlPair = func(pm *opsapi.PairManager, w http.ResponseWriter, r *http.Request) {
				pairCalls.Add(1)
				origHandlePair(pm, w, r)
			}
			t.Cleanup(func() { handleControlPair = origHandlePair })

			jobStarted := make(chan context.Context, 1)
			allowJobFinish := make(chan struct{})
			var jobOnce sync.Once
			releaseJob := func() { jobOnce.Do(func() { close(allowJobFinish) }) }
			defer releaseJob()
			origCronRunner := cronJobRunner
			cronJobRunner = func(a *App, ctx context.Context, job cron.JobSpec) error {
				jobStarted <- ctx
				<-allowJobFinish
				return a.runJob(ctx, job)
			}
			t.Cleanup(func() { cronJobRunner = origCronRunner })

			storesClosing := make(chan struct{}, 1)
			allowStoresClose := make(chan struct{})
			var storesOnce sync.Once
			releaseStores := func() { storesOnce.Do(func() { close(allowStoresClose) }) }
			defer releaseStores()
			origCloseOpened := closeOpenedStores
			closeOpenedStores = func(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
				select {
				case storesClosing <- struct{}{}:
				default:
				}
				<-allowStoresClose
				return origCloseOpened(cronSvc, tickets, inbox, store, users)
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
				t.Fatalf("ServeWithOptions exited early: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for cron job to start")
			}
			waitLocalServerRunning(t, home, serveErrCh)

			// 运行期先成功签发一次配对码，确认计数变为 1。
			if issued, err := Pair(context.Background(), home, PairRequest{}); err != nil || len(issued.Code) != 64 {
				t.Fatalf("Pair while running = %+v, %v", issued, err)
			}
			if got := pairCalls.Load(); got != 1 {
				t.Fatalf("handleControlPair call count after running Pair = %d, want 1", got)
			}

			if tc.viaCancel {
				cancel()
			} else {
				stopCode, _, stopRaw := rawUnixRequest(t, SocketPath(home), http.MethodPost, "/stop", "")
				if stopCode != http.StatusOK {
					t.Fatalf("POST /stop = %d %s, want 200", stopCode, stopRaw)
				}
			}

			select {
			case <-jobCtx.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for stopping state")
			}

			// 内核关闭期间：/pair 拒绝且不触碰 auth，/status 与 /stop 可用。
			assertStoppingEndpoints(t, home, &pairCalls)

			releaseJob()
			select {
			case <-storesClosing:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for store close stage")
			}

			// 存储关闭期间：/pair 同样拒绝且不触碰 auth，/status 与 /stop 仍可用。
			assertStoppingEndpoints(t, home, &pairCalls)

			releaseStores()
			select {
			case err := <-serveErrCh:
				if err != nil {
					t.Fatalf("ServeWithOptions: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("ServeWithOptions did not exit after releasing stores")
			}
		})
	}
}

func TestSvcProgramStopWaitsForDonePastOldTimeout(t *testing.T) {
	wantErr := errors.New("server close failed")
	for _, tc := range []struct {
		name    string
		wantErr error
	}{
		{name: "nil_result"},
		{name: "real_error", wantErr: wantErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				canceled := make(chan struct{})
				done := make(chan error, 1)
				prg := &svcProgram{
					cancel: func() { close(canceled) },
					done:   done,
				}

				stopErrCh := make(chan error, 1)
				go func() {
					stopErrCh <- prg.Stop(nil)
				}()

				synctest.Wait()
				select {
				case <-canceled:
				default:
					t.Fatal("expected Stop to call cancel")
				}
				prg.mu.Lock()
				stopping := prg.stopping
				prg.mu.Unlock()
				if !stopping {
					t.Fatal("expected Stop to mark stopping")
				}

				// 推进虚拟时钟超过旧的 20s 固定超时与默认停止预算余量（40s）。
				time.Sleep(2 * time.Minute)
				synctest.Wait()

				select {
				case err := <-stopErrCh:
					t.Fatalf("Stop returned prematurely before server done: %v", err)
				default:
				}

				done <- tc.wantErr
				if got := <-stopErrCh; !errors.Is(got, tc.wantErr) {
					t.Fatalf("Stop err = %v, want %v", got, tc.wantErr)
				}
			})
		})
	}
}
