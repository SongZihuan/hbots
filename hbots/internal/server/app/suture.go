package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thejerf/suture/v4"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
)

// ServeOptions 配置 [App.ServeWithOptions] 的可选监听与控制面参数。
type ServeOptions struct {
	// Pair 是可选的外部配对管理器；为 nil 时使用实例默认管理器。
	Pair *opsapi.PairManager
	// SocketPath 非空时启用的本机 Unix 域套接字控制面路径。
	SocketPath string
	// Home 是本机控制面 /status 报告的服务端数据目录。
	Home string
	// Version 是 /v1/ops/status 与 /status 报告的构建版本号；为空时使用 [config.Version]。
	Version string
	// DisableHTTP 为 true 时不监听 TCP 端口（仅运行内核与可选本机 IPC）。
	DisableHTTP bool
}

// Serve 使用 suture/v4 托管内核与各 HTTP 监听端口，阻塞直至 ctx 取消或出现致命错误。
func (a *App) Serve(ctx context.Context) error {
	return a.ServeWithOptions(ctx, ServeOptions{})
}

// ServeWithOptions 使用两层 suture/v4 托管树运行本机 IPC、HTTP 接入层与 BotGate 内核。
//
// 关闭顺序：
//  1. 停止接入层（各 HTTP Server 与本机 IPC），按 shutdown_timeout 排空在途 HTTP 请求；
//  2. 调用 closeHook 停止接收新 hook 请求并排空处理中的 hook worker（此时内核仍处于运行态）；
//  3. 取消独立内核上下文，等待 botgate.Instance.Serve 完成退出并释放全部子系统存储。
func (a *App) ServeWithOptions(ctx context.Context, opts ServeOptions) error {
	if a == nil {
		return fmt.Errorf("app is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	if a.stopped || a.started || a.kernel == nil {
		a.mu.Unlock()
		return fmt.Errorf("app is not startable")
	}
	a.started = true
	a.startedAt = time.Now().UTC()
	if opts.Pair != nil {
		a.pair = opts.Pair
	}
	pm := a.pair
	authSvc := a.auth
	secretsSvc := a.secrets
	notifySvc := a.notify
	kernel := a.kernel
	cfg := a.cfg
	startedAt := a.startedAt
	a.mu.Unlock()

	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = config.Version()
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var (
		ipc           *localipc.Server
		stopRequested atomic.Bool
		err           error
	)

	// 启动前先抢占本机控制套接字单实例锁，避免重复实例触碰数据库或端口。
	if strings.TrimSpace(opts.SocketPath) != "" {
		controlMux := http.NewServeMux()
		controlMux.HandleFunc("POST /pair", pm.HandleControlIssue)
		ipc, err = localipc.Listen(localipc.Options{
			SocketPath: opts.SocketPath,
			Handler:    controlMux,
			StatusFunc: func() any {
				state := "starting"
				if a.Running() {
					state = "running"
				}
				return Status{
					OK:        state == "running",
					State:     state,
					PID:       os.Getpid(),
					StartedAt: startedAt,
					Home:      opts.Home,
					Addr:      cfg.Server.HTTP.Addr,
					OpsAddr:   cfg.Server.HTTP.OpsAddr,
					Version:   version,
				}
			},
		})
		if err != nil {
			a.mu.Lock()
			a.started = false
			a.mu.Unlock()
			return err
		}
	}

	pm.BindAuth(authSvc)
	defer pm.BindAuth(nil)

	shutdownTimeout := cfg.Server.HTTP.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = 5 * time.Second
	}
	supTimeout := max(30*time.Second, shutdownTimeout+20*time.Second)

	ingressSup := suture.New("hbots-ingress", suture.Spec{
		Timeout:   supTimeout,
		EventHook: func(suture.Event) {},
	})
	if ipc != nil {
		ingressSup.Add(&localipcService{
			ipc:           ipc,
			cancelRoot:    cancelRun,
			stopRequested: &stopRequested,
		})
	}
	if !opts.DisableHTTP {
		for _, spec := range buildHTTPServices(a, cfg, authSvc, secretsSvc, notifySvc, kernel, pm, version, startedAt, shutdownTimeout) {
			ingressSup.Add(spec)
		}
	}

	ingressDrained := make(chan struct{})
	var drainOnce sync.Once
	markDrained := func() {
		drainOnce.Do(func() {
			close(ingressDrained)
		})
	}

	var (
		kernelErrMu sync.Mutex
		kernelErr   error
	)

	rootSup := suture.New("hbots", suture.Spec{
		Timeout:   supTimeout,
		EventHook: func(suture.Event) {},
	})
	rootSup.Add(&ingressCoordinatorService{
		sup:       ingressSup,
		closeHook: a.closeHook,
		onDrained: markDrained,
	})
	rootSup.Add(&kernelService{
		app:            a,
		kernel:         kernel,
		ingressDrained: ingressDrained,
		recordErr: func(e error) {
			kernelErrMu.Lock()
			kernelErr = e
			kernelErrMu.Unlock()
		},
	})

	a.active.Store(true)
	serveErr := rootSup.Serve(runCtx)
	a.active.Store(false)
	markDrained()
	hookErr := a.closeHook()
	closeErr := a.Close()

	kernelErrMu.Lock()
	kErr := kernelErr
	kernelErrMu.Unlock()

	if stopRequested.Load() {
		return errors.Join(hookErr, closeErr)
	}
	if kErr != nil {
		if ctx.Err() != nil && errors.Is(kErr, context.Canceled) {
			return errors.Join(ctx.Err(), hookErr, closeErr)
		}
		return errors.Join(kErr, hookErr, closeErr)
	}
	if ctx.Err() != nil && (serveErr == nil || errors.Is(serveErr, context.Canceled)) {
		return errors.Join(ctx.Err(), hookErr, closeErr)
	}
	if errors.Is(serveErr, context.Canceled) {
		serveErr = nil
	}
	return errors.Join(serveErr, hookErr, closeErr)
}

func buildHTTPServices(
	a *App,
	cfg config.Config,
	authSvc *auth.Service,
	secretsSvc *secret.Service,
	notifySvc *notify.Service,
	kernel *botgate.Instance,
	pm *opsapi.PairManager,
	version string,
	startedAt time.Time,
	shutdownTimeout time.Duration,
) []*httpServerService {
	opsAddr := strings.TrimSpace(cfg.Server.HTTP.OpsAddr)
	hookAddr := strings.TrimSpace(cfg.Server.HTTP.HookAddr)
	hookHandler := a.HookHandler()

	var gwHookHandler http.Handler
	if hookHandler != nil && hookAddr == "" {
		gwHookHandler = hookHandler
	}
	gwHandler := gateway.NewHandler(gateway.Options{
		Gate:        kernel,
		Auth:        authSvc,
		Exchanger:   authSvc,
		PublicURL:   cfg.Server.HTTP.PublicURL,
		HookHandler: gwHookHandler,
		Ready:       a.Running,
	})
	opsHandler := opsapi.NewHandler(opsapi.Options{
		Auth:         authSvc,
		Secrets:      secretsSvc,
		Notify:       notifySvc,
		Pipelines:    kernel,
		PipelinesDir: cfg.Kernel.PipelinesDir,
		Pair:         pm,
		Version:      version,
		Addr:         cfg.Server.HTTP.Addr,
		OpsAddr:      opsAddr,
		StartedAt:    startedAt,
		Ready:        a.Running,
	})

	mainHandler := gwHandler
	if opsAddr == "" {
		mux := http.NewServeMux()
		mux.Handle("/v1/ops/", opsHandler)
		mux.Handle("/", gwHandler)
		mainHandler = mux
	}

	svcs := []*httpServerService{
		{
			name:            "http-gateway",
			addr:            cfg.Server.HTTP.Addr,
			shutdownTimeout: shutdownTimeout,
			server: &http.Server{
				Addr:              cfg.Server.HTTP.Addr,
				Handler:           mainHandler,
				ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout,
			},
		},
	}
	if opsAddr != "" {
		svcs = append(svcs, &httpServerService{
			name:            "http-ops",
			addr:            opsAddr,
			shutdownTimeout: shutdownTimeout,
			server: &http.Server{
				Addr:              opsAddr,
				Handler:           opsHandler,
				ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout,
			},
		})
	}
	if hookHandler != nil && hookAddr != "" {
		hookMux := http.NewServeMux()
		hookMux.Handle("/v1/hooks/", gateway.RequireReady(a.Running, hookHandler))
		svcs = append(svcs, &httpServerService{
			name:            "http-hook",
			addr:            hookAddr,
			shutdownTimeout: shutdownTimeout,
			server: &http.Server{
				Addr:              hookAddr,
				Handler:           hookMux,
				ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout,
				ReadTimeout:       cfg.Server.HTTP.ReadHeaderTimeout + shutdownTimeout,
			},
		})
	}
	return svcs
}

type ingressCoordinatorService struct {
	sup       *suture.Supervisor
	closeHook func() error
	onDrained func()
}

func (s *ingressCoordinatorService) String() string { return "hbots.ingress" }

func (s *ingressCoordinatorService) Serve(ctx context.Context) error {
	defer func() {
		_ = s.closeHook()
		s.onDrained()
	}()
	err := s.sup.Serve(ctx)
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", suture.ErrTerminateSupervisorTree, err)
	}
	if ctx.Err() != nil {
		return err
	}
	return suture.ErrDoNotRestart
}

type httpServerService struct {
	name            string
	addr            string
	shutdownTimeout time.Duration
	server          *http.Server
}

func (s *httpServerService) String() string { return s.name }

func (s *httpServerService) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("%w: listen %s: %w", suture.ErrTerminateSupervisorTree, s.addr, err)
	}
	serveErrCh := make(chan error, 1)
	go func() {
		err := s.server.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		serveErrCh <- err
	}()
	select {
	case err := <-serveErrCh:
		_ = ln.Close()
		if err != nil && ctx.Err() == nil {
			return fmt.Errorf("%w: %s: %w", suture.ErrTerminateSupervisorTree, s.name, err)
		}
		return suture.ErrDoNotRestart
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout)
		defer cancel()
		_ = s.server.Shutdown(shutdownCtx)
		_ = s.server.Close()
		_ = ln.Close()
		// Shutdown/Close 后等待 Serve 退出，避免遗留 goroutine。
		if err := <-serveErrCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = err
		}
		return ctx.Err()
	}
}

type localipcService struct {
	ipc           *localipc.Server
	cancelRoot    context.CancelFunc
	stopRequested *atomic.Bool
}

func (s *localipcService) String() string { return "hbots.localipc" }

func (s *localipcService) Serve(ctx context.Context) error {
	err := s.ipc.Serve(ctx)
	if ctx.Err() == nil {
		s.stopRequested.Store(true)
		s.cancelRoot()
		if err != nil {
			return fmt.Errorf("%w: localipc: %w", suture.ErrTerminateSupervisorTree, err)
		}
		return suture.ErrDoNotRestart
	}
	return err
}

type kernelService struct {
	app            *App
	kernel         *botgate.Instance
	ingressDrained <-chan struct{}
	recordErr      func(error)
}

func (s *kernelService) String() string { return "hbots.kernel" }

func (s *kernelService) Serve(ctx context.Context) error {
	kernelCtx, kernelCancel := context.WithCancel(context.Background())
	defer kernelCancel()

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	// 等待内核就绪后触发未完成的 hook 事件重放。
	go func() {
		defer wg.Done()
		select {
		case <-s.kernel.Ready():
			if ctx.Err() == nil && s.app.Running() {
				s.app.ReplayHooks()
			}
		case <-done:
		}
	}()

	// 外部 ctx 取消后，必须先等待接入层与 hook worker 排空再取消内核上下文。
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			<-s.ingressDrained
			kernelCancel()
		case <-done:
		}
	}()

	err := s.kernel.Serve(kernelCtx)
	close(done)
	wg.Wait()

	if err != nil {
		if ctx.Err() == nil || !errors.Is(err, context.Canceled) {
			s.recordErr(err)
		}
		if ctx.Err() == nil {
			return fmt.Errorf("%w: kernel: %w", suture.ErrTerminateSupervisorTree, err)
		}
		return err
	}
	if ctx.Err() == nil {
		return suture.ErrDoNotRestart
	}
	return ctx.Err()
}
