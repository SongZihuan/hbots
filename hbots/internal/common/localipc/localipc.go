package localipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"
)

// 控制面目录/文件权限、优雅关闭超时与客户端默认请求超时常量。
const (
	dirMode         = 0o700
	fileMode        = 0o600
	shutdownTimeout = 5 * time.Second
	// DefaultTimeout 是本机控制面客户端未指定超时时使用的默认请求超时。
	DefaultTimeout = 5 * time.Second
)

// 控制面运行状态哨兵错误。
var (
	// ErrAlreadyRunning 表示已有其他进程持有该套接字路径对应的单实例文件锁。
	ErrAlreadyRunning = errors.New("localipc: instance already running")
	// ErrNotRunning 表示客户端无法连接目标本机控制套接字。
	ErrNotRunning = errors.New("localipc: socket not available")
)

// Status 描述控制面 GET /status 的默认响应体。
type Status struct {
	// OK 表示控制面实例是否正常可用。
	OK bool `json:"ok"`
	// PID 是当前控制面进程 ID。
	PID int `json:"pid"`
}

// Options 配置 [Listen] 创建的本机控制面服务端。
type Options struct {
	// SocketPath 是 Unix 域套接字文件路径（必填）。
	SocketPath string
	// Handler 挂载除 /status 与 /stop 之外的自定义控制面路由。
	Handler http.Handler
	// OnStop 在收到 POST /stop 请求时异步触发；非 nil 时不再由本服务自动退出监听，
	// 供宿主自行编排停机流程并在全部资源释放完成后显式调用 [Server.Close]。
	OnStop func()
	// OnShutdown 在关闭 HTTP 监听后、删除套接字与释放锁之前执行。
	OnShutdown func(context.Context) error
	// StatusFunc 自定义 GET /status 的 JSON 响应对象；为 nil 时返回默认 [Status]。
	StatusFunc func() any
}

// Server 表示基于 Unix 域套接字与单实例文件锁的本机控制面 HTTP 服务端。
type Server struct {
	opts                Options
	lock                *flock.Flock
	ln                  net.Listener
	httpSrv             *http.Server
	stop                chan struct{}
	stopOnce, closeOnce sync.Once
	closeErr            error
}

// Listen 获取单实例文件锁、清理陈旧套接字并开始监听 Unix 域套接字。
func Listen(opts Options) (*Server, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("localipc: socket path is required")
	}
	dir := filepath.Dir(opts.SocketPath)
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("localipc: create socket dir: %w", err)
	}
	if errors.Is(statErr, os.ErrNotExist) {
		if err := chmodUnix(dir, dirMode); err != nil {
			return nil, err
		}
	}
	lock := flock.New(opts.SocketPath+".lock", flock.SetPermissions(fileMode))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("localipc: acquire lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("%w: %s", ErrAlreadyRunning, opts.SocketPath)
	}
	if err := removeStaleSocket(opts.SocketPath); err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	ln, err := net.Listen("unix", opts.SocketPath)
	if err != nil {
		_ = lock.Unlock()
		return nil, fmt.Errorf("localipc: listen: %w", err)
	}
	if err := chmodUnix(opts.SocketPath, fileMode); err != nil {
		_ = ln.Close()
		_ = os.Remove(opts.SocketPath)
		_ = lock.Unlock()
		return nil, err
	}
	s := &Server{opts: opts, lock: lock, ln: ln, stop: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		if opts.StatusFunc != nil {
			writeJSON(w, opts.StatusFunc())
			return
		}
		writeJSON(w, Status{OK: true, PID: os.Getpid()})
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
		if opts.OnStop != nil {
			go opts.OnStop()
			return
		}
		go s.requestStop()
	})
	if opts.Handler != nil {
		mux.Handle("/", opts.Handler)
	}
	s.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

// Start 在后台启动本机控制面 HTTP 服务，并在监听循环退出时发送非关闭错误。
// 与 [Server.Serve] 不同，Start 不会注册操作系统信号监听，也不会在退出时自动关闭套接字；
// 调用方需在全部关闭流程完成后显式调用 [Server.Close] 删除套接字并释放文件锁。
func (s *Server) Start() <-chan error {
	errCh := make(chan error, 1)
	go func() {
		err := s.httpSrv.Serve(s.ln)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		errCh <- err
	}()
	return errCh
}

// Serve 处理控制面请求，直到 ctx 取消、收到 SIGINT/SIGTERM、触发 POST /stop 或调用 [Server.Close]。
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := s.Start()
	var (
		serveErr  error
		serveDone bool
	)
	select {
	case <-ctx.Done():
	case <-s.stop:
	case serveErr = <-errCh:
		serveDone = true
	}
	closeErr := s.Close()
	if !serveDone {
		serveErr = <-errCh
	}
	return errors.Join(serveErr, closeErr)
}

// Close 幂等地关闭 HTTP 服务、执行 OnShutdown 回调、删除套接字文件并释放文件锁。
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.requestStop()
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		var errs []error
		if s.httpSrv != nil {
			if err := s.httpSrv.Shutdown(ctx); err != nil {
				errs = append(errs, err)
				_ = s.httpSrv.Close()
			}
		}
		if s.opts.OnShutdown != nil {
			errs = append(errs, s.opts.OnShutdown(ctx))
		}
		if s.ln != nil {
			_ = s.ln.Close()
		}
		if err := os.Remove(s.opts.SocketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
		if s.lock != nil {
			errs = append(errs, s.lock.Unlock())
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

// requestStop 幂等地关闭停止信号通道以触发服务退出。
func (s *Server) requestStop() { s.stopOnce.Do(func() { close(s.stop) }) }

// writeJSON 将响应对象编码为 JSON 写入 HTTP 响应体。
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// chmodUnix 在非 Windows 平台上收紧 Unix 套接字或其父目录权限。
func chmodUnix(path string, mode os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("localipc: chmod %s: %w", path, err)
	}
	return nil
}

// removeStaleSocket 在确认无活跃锁持有后清理残留的旧套接字文件。
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("localipc: stat socket: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("localipc: socket path is a directory: %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("localipc: remove stale socket: %w", err)
	}
	return nil
}

// Client 通过 Unix 域套接字访问 [Server]。
type Client struct {
	path string
	hc   *http.Client
}

// NewClient 创建一个拨号到 socketPath 的控制面客户端；timeout 非正时采用 [DefaultTimeout]。
func NewClient(socketPath string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{path: socketPath, hc: &http.Client{Timeout: timeout, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			if err != nil {
				return nil, wrapDialError(socketPath, err)
			}
			return conn, nil
		},
	}}}
}

// Ping 检查本机控制面服务端是否可达。
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Status(ctx)
	return err
}

// Status 请求 GET /status 并解码默认状态响应。
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	return st, err
}

// Stop 发送 POST /stop 触发本机控制面优雅停机。
func (c *Client) Stop(ctx context.Context) error {
	return c.DoJSON(ctx, http.MethodPost, "/stop", nil, nil)
}

// DoJSON 通过 Unix 域套接字发送可选 JSON 请求体并将成功响应解码到 out。
func (c *Client) DoJSON(ctx context.Context, method, path string, in, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("localipc: encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localipc"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return wrapDialError(c.path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("localipc: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var body struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.Error) != "" {
			return errors.New(strings.TrimSpace(body.Error))
		}
		return fmt.Errorf("localipc: %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("localipc: decode response: %w", err)
	}
	return nil
}

// wrapDialError 将底层拨号失败错误归类为 [ErrNotRunning] 或保留取消/超时语义。
func wrapDialError(path string, err error) error {
	if err == nil || errors.Is(err, ErrNotRunning) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("localipc: %w", err)
	}
	var op *net.OpError
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || (errors.As(err, &op) && op.Op == "dial") {
		return fmt.Errorf("%w: %s: %w", ErrNotRunning, path, err)
	}
	return fmt.Errorf("localipc: %w", err)
}
