package app

import (
	"context"
	"encoding/json"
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
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
)

var (
	// bindPairAuth 为配对管理器绑定或解绑认证服务，测试可替换以观察调用顺序。
	bindPairAuth = func(pm *opsapi.PairManager, svc *auth.Service) {
		pm.BindAuth(svc)
	}
	// startControlIPC 开始服务本机控制套接字，测试可替换以观察调用顺序。
	startControlIPC = func(ipc *localipc.Server) <-chan error {
		return ipc.Start()
	}
	// handleControlPair 处理本机控制面 POST /pair，测试可替换以确认停止期间未被调用。
	handleControlPair = func(pm *opsapi.PairManager, w http.ResponseWriter, r *http.Request) {
		pm.HandleControlIssue(w, r)
	}
)

// supervisorStopTimeout 计算 suture 托管树停止超时；
// 该值仅约束托管树内的服务停止，不包含托管树返回后的 closeHook、存储 Close 与本机 IPC Close。
func supervisorStopTimeout(cfg config.Config) time.Duration {
	return max(30*time.Second, resolveHTTPShutdownTimeout(cfg)+20*time.Second)
}

// resolveHTTPShutdownTimeout 返回配置中的 HTTP 优雅停止超时，未配置时取默认值。
func resolveHTTPShutdownTimeout(cfg config.Config) time.Duration {
	if cfg.Server.HTTP.ShutdownTimeout > 0 {
		return cfg.Server.HTTP.ShutdownTimeout
	}
	return config.DefaultConfig().Server.HTTP.ShutdownTimeout
}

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
// 外部 ctx 正常取消且所有关闭步骤成功时返回 nil；关闭步骤出错时保留并返回真实错误。
func (a *App) Serve(ctx context.Context) error {
	return a.ServeWithOptions(ctx, ServeOptions{})
}

// ServeWithOptions 使用两层 suture/v4 托管树运行 HTTP 接入层与 BotGate 内核，
// 并将本机 IPC 作为控制通道置于托管树之外，在全部资源关闭完成后最后退出。
//
// 外部 ctx 正常取消且所有关闭步骤成功时返回 nil；若运行或关闭步骤出错，仅返回真实错误而不混入 ctx.Err()。
//
// 关闭顺序：
//  1. 停止接入层各 HTTP Server，按 shutdown_timeout 排空在途 HTTP 请求；
//  2. 调用 closeHook 停止接收新 hook 请求并排空处理中的 hook worker（此时内核仍处于运行态）；
//  3. 取消独立内核上下文，等待 botgate.Instance.Serve 完成退出；
//  4. 调用 Close 释放全部子系统存储并解绑配对认证；
//  5. 最后关闭本机 IPC、删除 control.sock 并释放单实例文件锁。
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
		ipc      *localipc.Server
		ipcDone  chan struct{}
		ipcErrMu sync.Mutex
		ipcErr   error
		stopping atomic.Bool
		err      error
	)

	isStopping := func() bool {
		return stopping.Load() || runCtx.Err() != nil
	}

	// 启动前先抢占本机控制套接字单实例锁，避免重复实例触碰数据库或端口。
	if strings.TrimSpace(opts.SocketPath) != "" {
		controlMux := http.NewServeMux()
		controlMux.HandleFunc("POST /pair", func(w http.ResponseWriter, r *http.Request) {
			if isStopping() {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(commonopsapi.ErrorResponse{Error: "服务正在停止"})
				return
			}
			handleControlPair(pm, w, r)
		})
		ipc, err = localipc.Listen(localipc.Options{
			SocketPath: opts.SocketPath,
			Handler:    controlMux,
			OnStop: func() {
				stopping.Store(true)
				cancelRun()
			},
			StatusFunc: func() any {
				state := "starting"
				switch {
				case isStopping():
					state = "stopping"
				case a.Running():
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
		defer func() { _ = ipc.Close() }()
	}

	bindPairAuth(pm, authSvc)
	defer bindPairAuth(pm, nil)

	// 必须在 BindAuth 完成后才开始服务本机控制面，避免启动窗口内的 POST /pair 打到未绑定的配对管理器。
	if ipc != nil {
		ipcDone = make(chan struct{})
		ipcServeCh := startControlIPC(ipc)
		go func() {
			defer close(ipcDone)
			if serveErr := <-ipcServeCh; serveErr != nil {
				ipcErrMu.Lock()
				ipcErr = fmt.Errorf("localipc: %w", serveErr)
				ipcErrMu.Unlock()
				stopping.Store(true)
				cancelRun()
			}
		}()
	}

	shutdownTimeout := resolveHTTPShutdownTimeout(cfg)
	supTimeout := supervisorStopTimeout(cfg)

	ingressSup := suture.New("hbots-ingress", suture.Spec{
		Timeout:   supTimeout,
		EventHook: func(suture.Event) {},
	})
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
	rootCanceled := runCtx.Err() != nil
	stopping.Store(true)
	a.active.Store(false)
	markDrained()
	hookErr := a.closeHook()
	bindPairAuth(pm, nil)
	closeErr := a.Close()
	if closeErr == nil {
		closeErr = hookErr
	}

	var ipcCloseErr error
	if ipc != nil {
		ipcCloseErr = ipc.Close()
		<-ipcDone
	}

	ipcErrMu.Lock()
	iErr := ipcErr
	ipcErrMu.Unlock()

	kernelErrMu.Lock()
	kErr := kernelErr
	kernelErrMu.Unlock()

	var shutdownErrs []error
	if iErr != nil {
		shutdownErrs = append(shutdownErrs, iErr)
	}
	if kErr != nil {
		if rootCanceled {
			kErr = stripCancelErr(kErr, context.Canceled)
		}
		if kErr != nil {
			shutdownErrs = append(shutdownErrs, kErr)
		}
	}
	if serveErr != nil {
		if rootCanceled {
			if ctx.Err() == context.DeadlineExceeded {
				serveErr = stripCancelErr(serveErr, context.Canceled, context.DeadlineExceeded)
			} else {
				serveErr = stripCancelErr(serveErr, context.Canceled)
			}
		}
		if serveErr != nil && (kErr == nil || !errors.Is(serveErr, kErr)) {
			shutdownErrs = append(shutdownErrs, serveErr)
		}
	}
	if closeErr != nil {
		shutdownErrs = append(shutdownErrs, closeErr)
	}
	if ipcCloseErr != nil {
		shutdownErrs = append(shutdownErrs, ipcCloseErr)
	}
	return errors.Join(shutdownErrs...)
}

// stripCancelErr 从单错误或 errors.Join 多错误树中剔除与 cancelErrs 精确匹配的标准上下文取消错误，
// 保留其他真实运行或关闭错误（包括包装了取消错误的业务错误）。
func stripCancelErr(err error, cancelErrs ...error) error {
	if err == nil {
		return nil
	}
	for _, target := range cancelErrs {
		if err == target {
			return nil
		}
	}
	type multiUnwrapper interface {
		Unwrap() []error
	}
	if multi, ok := err.(multiUnwrapper); ok {
		parts := multi.Unwrap()
		kept := make([]error, 0, len(parts))
		for _, part := range parts {
			if rem := stripCancelErr(part, cancelErrs...); rem != nil {
				kept = append(kept, rem)
			}
		}
		return errors.Join(kept...)
	}
	return err
}

// buildHTTPServices 根据监听端口配置构造 gateway、ops 与可选 hook HTTP 服务项。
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

// ingressCoordinatorService 托管接入层子监督树并在退出时先排空 hook worker。
type ingressCoordinatorService struct {
	sup       *suture.Supervisor
	closeHook func() error
	onDrained func()
}

// String 返回服务在 suture 托管树中的标识名。
func (s *ingressCoordinatorService) String() string { return "hbots.ingress" }

// Serve 运行接入层托管树，在退出前执行 closeHook 并通知内核接入层已排空。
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

// httpServerService 将单个 net/http.Server 适配为 suture.Service。
type httpServerService struct {
	name            string
	addr            string
	shutdownTimeout time.Duration
	server          *http.Server
}

// String 返回 HTTP 监听服务名。
func (s *httpServerService) String() string { return s.name }

// Serve 监听 TCP 端口并在上下文取消时执行带超时的优雅关闭。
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

// kernelService 将 BotGate 内核生命周期适配为 suture.Service，确保先停接入层再停内核。
type kernelService struct {
	app            *App
	kernel         *botgate.Instance
	ingressDrained <-chan struct{}
	recordErr      func(error)
}

// String 返回内核服务标识名。
func (s *kernelService) String() string { return "hbots.kernel" }

// Serve 运行内核并在就绪后触发 hook 重放，关闭前等待接入层与 hook 排空。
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
		if ctx.Err() == nil {
			s.recordErr(err)
			return fmt.Errorf("%w: kernel: %w", suture.ErrTerminateSupervisorTree, err)
		}
		if realErr := stripCancelErr(err, context.Canceled); realErr != nil {
			s.recordErr(realErr)
			return realErr
		}
		return err
	}
	if ctx.Err() == nil {
		return suture.ErrDoNotRestart
	}
	return ctx.Err()
}
