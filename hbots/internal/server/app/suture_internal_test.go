package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

// stripCancelErr is a tiny pure error-tree transform; its wrapped versus joined
// error distinctions are impractical to induce through the public server API.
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

func TestRunCancelAndDeadlineReturnStoreCloseError(t *testing.T) {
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

	for _, tc := range []struct {
		name        string
		useDeadline bool
	}{
		{name: "cancel_with_close_error"},
		{name: "deadline_with_close_error", useDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := setupTestServerHome(t, "")
			closeErr := errors.New("store close failed")
			origCloseOpened := closeOpenedStores
			closeOpenedStores = func(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
				return errors.Join(origCloseOpened(cronSvc, tickets, inbox, store, users), closeErr)
			}
			t.Cleanup(func() { closeOpenedStores = origCloseOpened })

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
			if !errors.Is(err, closeErr) {
				t.Fatalf("Run err = %v, want error wrapping %v", err, closeErr)
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Run err = %v, must not include context cancellation error", err)
			}
		})
	}
}
