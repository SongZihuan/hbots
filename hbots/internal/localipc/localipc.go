// Package localipc provides a Unix-domain HTTP control server and client with a
// single-instance file lock. It is reused by hbots server and client daemon.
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

const (
	dirMode         = 0o700
	fileMode        = 0o600
	DefaultTimeout  = 5 * time.Second
	shutdownTimeout = 5 * time.Second
)

var (
	// ErrAlreadyRunning is returned when another process already holds the socket lock.
	ErrAlreadyRunning = errors.New("localipc: instance already running")
	// ErrNotRunning is returned when the client cannot reach the control socket.
	ErrNotRunning = errors.New("localipc: socket not available")
)

type Status struct {
	OK  bool `json:"ok"`
	PID int  `json:"pid"`
}

type Options struct {
	SocketPath string
	Handler    http.Handler
	OnShutdown func(context.Context) error
	StatusFunc func() any
}

type Server struct {
	opts                Options
	lock                *flock.Flock
	ln                  net.Listener
	httpSrv             *http.Server
	stop                chan struct{}
	stopOnce, closeOnce sync.Once
	closeErr            error
}

// Listen acquires the lock, removes a leftover socket, and starts listening.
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
		go s.requestStop()
	})
	if opts.Handler != nil {
		mux.Handle("/", opts.Handler)
	}
	s.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

// Serve handles control requests until ctx ends, SIGINT/SIGTERM, POST /stop, or Close.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		err := s.httpSrv.Serve(s.ln)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		errCh <- err
	}()
	var serveErr error
	select {
	case <-ctx.Done():
	case <-s.stop:
	case serveErr = <-errCh:
	}
	return errors.Join(serveErr, s.Close())
}

// Close shuts down HTTP, runs OnShutdown, removes the socket, and releases the lock.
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

func (s *Server) requestStop() { s.stopOnce.Do(func() { close(s.stop) }) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func chmodUnix(path string, mode os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("localipc: chmod %s: %w", path, err)
	}
	return nil
}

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

// Client talks to a localipc Server over a Unix socket.
type Client struct {
	path string
	hc   *http.Client
}

// NewClient returns a Client that dials socketPath. Non-positive timeout uses DefaultTimeout.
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

// Ping checks that the control server is reachable.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Status(ctx)
	return err
}

// Status fetches GET /status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	return st, err
}

// Stop requests POST /stop so the server begins graceful shutdown.
func (c *Client) Stop(ctx context.Context) error {
	return c.DoJSON(ctx, http.MethodPost, "/stop", nil, nil)
}

// DoJSON sends an HTTP request over the Unix socket with optional JSON bodies.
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
