// Package host manages the hbots server home directory, control socket, and lifecycle.
package host

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"

	"github.com/SongZihuan/hbots/hbots/internal/localipc"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/control"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

// Status is the control socket /status payload.
type Status struct {
	OK        bool      `json:"ok"`
	State     string    `json:"state"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Home      string    `json:"home"`
	Addr      string    `json:"addr,omitempty"`
}

// ConfigView is the non-sensitive resolved server configuration.
type ConfigView = control.ServerConfigSummary

var executablePath = os.Executable

func ResolveHome(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return filepath.Abs(path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Join(home, ".hbots", "server"))
}

func DefaultHome() (string, error)  { return ResolveHome("") }
func SocketPath(home string) string { return filepath.Join(home, "control.sock") }
func ConfigPath(home, explicit string) string {
	if path := strings.TrimSpace(explicit); path != "" {
		return path
	}
	return filepath.Join(home, "config.yaml")
}
func client(home string) *localipc.Client { return localipc.NewClient(SocketPath(home), 0) }

func Init(home string) error {
	for _, dir := range []string{home, filepath.Join(home, "data"), filepath.Join(home, "pipelines"), filepath.Join(home, "keys")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		path := filepath.Join(home, "keys", name)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return err
		} else if err := os.WriteFile(path, buf, 0o600); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(home, "config.yaml")); err == nil {
		return nil
	}
	return os.WriteFile(filepath.Join(home, "config.yaml"), []byte("workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"127.0.0.1:8080\"\n"), 0o600)
}

func Validate(home, configPath string) error { return app.Check(ConfigPath(home, configPath)) }

func ConfigSummary(home, configPath string) (ConfigView, error) {
	svc, err := control.Open(ConfigPath(home, configPath))
	if err != nil {
		return ConfigView{}, err
	}
	return svc.ConfigSummary(), nil
}

func Probe(ctx context.Context, home string) (Status, error) {
	var st Status
	err := client(home).DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	if errors.Is(err, localipc.ErrNotRunning) {
		return Status{State: "stopped", Home: home}, nil
	}
	if st.Home == "" {
		st.Home = home
	}
	return st, err
}

func Halt(ctx context.Context, home string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := client(home).Stop(ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, err := Probe(ctx, home)
		if err == nil && st.State == "stopped" {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("server did not stop")
}

func Run(ctx context.Context, home, configPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := app.Load(ConfigPath(home, configPath))
	if err != nil {
		return err
	}
	startedAt, state, addr := time.Now().UTC(), "starting", cfg.Server.HTTP.Addr
	var mu sync.Mutex
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ipc, err := localipc.Listen(localipc.Options{SocketPath: SocketPath(home), StatusFunc: func() any {
		mu.Lock()
		defer mu.Unlock()
		return Status{OK: state == "running", State: state, PID: os.Getpid(), StartedAt: startedAt, Home: home, Addr: addr}
	}, OnShutdown: func(context.Context) error { cancel(); return nil }})
	if err != nil {
		return err
	}
	appErr := make(chan error, 1)
	ipcErr := make(chan error, 1)
	go func() { ipcErr <- ipc.Serve(ctx) }()
	go func() { appErr <- gateway.ServeApp(runCtx, cfg) }()
	if err := waitHTTP(runCtx, addr, appErr); err != nil {
		cancel()
		_ = ipc.Close()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return nil
		}
		return err
	}
	mu.Lock()
	state = "running"
	mu.Unlock()
	select {
	case err := <-ipcErr:
		cancel()
		return errors.Join(err, <-appErr)
	case err := <-appErr:
		_ = ipc.Close()
		return errors.Join(err, <-ipcErr)
	}
}

func Spawn(ctx context.Context, home, configPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if st, err := Probe(ctx, home); err == nil && (st.State == "running" || st.State == "starting") {
		return fmt.Errorf("%w: %s", localipc.ErrAlreadyRunning, SocketPath(home))
	}
	exe, err := executablePath()
	if err != nil {
		return err
	}
	args := []string{"server", "start", "--foreground", "--home", home}
	if path := strings.TrimSpace(configPath); path != "" {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return absErr
		}
		args = append(args, "--config", abs)
	}
	logFile, err := os.OpenFile(filepath.Join(home, "server.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = logFile, logFile, detachSysProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := Probe(ctx, home); err == nil && st.State == "running" {
			_ = cmd.Process.Release()
			return nil
		}
		select {
		case <-ctx.Done():
			_ = stopChild(home, cmd)
			return ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
	_ = stopChild(home, cmd)
	return fmt.Errorf("server did not become ready")
}

func stopChild(home string, cmd *exec.Cmd) error {
	_ = Halt(context.Background(), home)
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
	return nil
}

func waitHTTP(ctx context.Context, addr string, appErr <-chan error) error {
	client, url := &http.Client{Timeout: 200 * time.Millisecond}, "http://"+control.DialAddr(addr)+"/healthz"
	for {
		select {
		case err := <-appErr:
			if err != nil {
				return err
			}
			return fmt.Errorf("assembly server stopped during startup")
		case <-ctx.Done():
			return ctx.Err()
		default:
			if resp, err := client.Get(url); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					select {
					case err := <-appErr:
						if err != nil {
							return err
						}
						return fmt.Errorf("assembly server stopped during startup")
					default:
						return nil
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

type svcProgram struct {
	home, config string
	cancel       context.CancelFunc
	done         chan error
}

func (p *svcProgram) Start(service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel, p.done = cancel, make(chan error, 1)
	go func() {
		err := Run(ctx, p.home, p.config)
		p.done <- err
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}()
	return nil
}

func (p *svcProgram) Stop(service.Service) error {
	if p.cancel != nil {
		p.cancel()
	}
	select {
	case err := <-p.done:
		return err
	case <-time.After(15 * time.Second):
		return fmt.Errorf("server stop timeout")
	}
}

func newService(home, configPath string) (service.Service, error) {
	exe, err := executablePath()
	if err != nil {
		return nil, err
	}
	args := []string{"server", "start", "--foreground", "--home", home}
	if path := strings.TrimSpace(configPath); path != "" {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return nil, absErr
		}
		args = append(args, "--config", abs)
	}
	return service.New(&svcProgram{home: home, config: configPath}, &service.Config{Name: "hbots-server", DisplayName: "HBots Server", Description: "HBots assembly server", Executable: exe, Arguments: args, Option: service.KeyValue{"UserService": true, "Restart": "on-failure"}})
}

func RunForeground(ctx context.Context, home, configPath string) error {
	if service.Interactive() {
		return Run(ctx, home, configPath)
	}
	svc, err := newService(home, configPath)
	if err != nil {
		return err
	}
	return svc.Run()
}

func ControlService(home, configPath, action string) (string, error) {
	svc, err := newService(home, configPath)
	if err != nil {
		return "", err
	}
	if action != "status" {
		return "", service.Control(svc, action)
	}
	st, err := svc.Status()
	if err != nil {
		return "", err
	}
	if st == service.StatusRunning {
		return "running", nil
	}
	return "stopped", nil
}
