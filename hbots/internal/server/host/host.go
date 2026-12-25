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
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
	"github.com/SongZihuan/hbots/templates"
)

// Status is the control socket /status payload.
type Status struct {
	OK        bool      `json:"ok"`
	State     string    `json:"state"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Home      string    `json:"home"`
	Addr      string    `json:"addr,omitempty"`
	OpsAddr   string    `json:"ops_addr,omitempty"`
}

// ConfigView is the non-sensitive resolved server configuration.
type ConfigView = control.ServerConfigSummary

type PairRequest = gateway.PairIssueRequest
type PairResult = gateway.PairIssueResponse
type OAuthGrantRequest = oauth.GrantIssueRequest
type OAuthGrantResult = oauth.GrantIssueResponse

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

// InitOptions configures server home initialization.
type InitOptions struct {
	Template string
	Force    bool
}

// InitResult reports what InitWithOptions exported.
type InitResult struct {
	Template        string
	Files           []string
	RequiredSecrets []string
}

func InitWithOptions(home string, opts InitOptions) (InitResult, error) {
	tplName := strings.TrimSpace(opts.Template)
	if tplName == "" {
		if opts.Force {
			return InitResult{}, fmt.Errorf("--force 仅在指定 --template 时有效")
		}
		return InitResult{}, Init(home)
	}
	tpl, err := templates.Get(tplName)
	if err != nil {
		return InitResult{}, err
	}
	if info, statErr := os.Stat(home); statErr == nil && !info.IsDir() {
		return InitResult{}, fmt.Errorf("目标路径 %s 不是目录", home)
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return InitResult{}, statErr
	}
	pipelinesDir := filepath.Join(home, "pipelines")
	if err := tpl.CheckExport(pipelinesDir, opts.Force); err != nil {
		return InitResult{}, err
	}
	if err := Init(home); err != nil {
		return InitResult{}, err
	}
	written, err := tpl.Export(pipelinesDir, opts.Force)
	if err != nil {
		return InitResult{}, err
	}
	return InitResult{Template: tpl.Name, Files: written, RequiredSecrets: tpl.RequiredSecrets}, nil
}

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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		st, err := Probe(ctx, home)
		if err == nil && st.State == "stopped" {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("server did not stop")
}

// Pair requests a one-time in-memory pairing code from the running server via control.sock.
func Pair(ctx context.Context, home string, req PairRequest) (PairResult, error) {
	if req.RevokeOld && strings.TrimSpace(req.Recover) == "" {
		return PairResult{}, gateway.ErrPairRevokeRequiresRecover
	}
	var res PairResult
	return res, client(home).DoJSON(ctx, http.MethodPost, "/pair", req, &res)
}

// OAuthGrant requests a one-time OAuth authorization code from the running server via control.sock.
func OAuthGrant(ctx context.Context, home, user string) (OAuthGrantResult, error) {
	target := strings.TrimSpace(user)
	if target == "" {
		return OAuthGrantResult{}, oauth.ErrGrantUserRequired
	}
	var res OAuthGrantResult
	return res, client(home).DoJSON(ctx, http.MethodPost, "/oauth/grant", OAuthGrantRequest{User: target}, &res)
}

// SetVersion sets the build version reported by the Ops HTTP status endpoint.
func SetVersion(v string) {
	if trimmed := strings.TrimSpace(v); trimmed != "" {
		gateway.Version = trimmed
	}
}

func Run(ctx context.Context, home, configPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := app.Load(ConfigPath(home, configPath))
	if err != nil {
		return err
	}
	startedAt, state, addr, opsAddr := time.Now().UTC(), "starting", cfg.Server.HTTP.Addr, cfg.Server.HTTP.OpsAddr
	var mu sync.Mutex
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	appDone := make(chan struct{})
	var appStop error
	pair, grants, controlMux := gateway.NewPairManager(), oauth.NewGrantManager(), http.NewServeMux()
	controlMux.HandleFunc("POST /pair", pair.HandleControlIssue)
	controlMux.HandleFunc("POST /oauth/grant", grants.HandleControlIssue)
	ipc, err := localipc.Listen(localipc.Options{SocketPath: SocketPath(home), Handler: controlMux, StatusFunc: func() any {
		mu.Lock()
		defer mu.Unlock()
		return Status{OK: state == "running", State: state, PID: os.Getpid(), StartedAt: startedAt, Home: home, Addr: addr, OpsAddr: opsAddr}
	}, OnShutdown: func(context.Context) error {
		cancel()
		<-appDone
		return appStop
	}})
	if err != nil {
		return err
	}
	ipcErr := make(chan error, 1)
	go func() { ipcErr <- ipc.Serve(ctx) }()
	go func() {
		appStop = gateway.ServeAppWithOptions(runCtx, cfg, gateway.ServeOptions{Pair: pair, Grants: grants})
		close(appDone)
	}()
	if err := waitHTTP(runCtx, addr, appDone, &appStop); err != nil {
		cancel()
		_ = ipc.Close()
		if runCtx.Err() != nil || ctx.Err() != nil {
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
		<-appDone
		return errors.Join(err, appStop)
	case <-appDone:
		_ = ipc.Close()
		return errors.Join(appStop, <-ipcErr)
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
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := Probe(ctx, home); err == nil && st.State == "running" && st.PID == cmd.Process.Pid {
			return nil
		}
		select {
		case err := <-waitErr:
			if err == nil {
				return fmt.Errorf("server exited during startup")
			}
			return fmt.Errorf("server exited during startup: %w", err)
		case <-ctx.Done():
			_ = stopChild(home, cmd, waitErr)
			return ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
	_ = stopChild(home, cmd, waitErr)
	return fmt.Errorf("server did not become ready")
}

func stopChild(home string, cmd *exec.Cmd, waitErr <-chan error) error {
	if st, err := Probe(context.Background(), home); err == nil && cmd.Process != nil && st.PID == cmd.Process.Pid {
		_ = Halt(context.Background(), home)
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	select {
	case err := <-waitErr:
		_ = err
	case <-time.After(5 * time.Second):
	}
	return nil
}

func waitHTTP(ctx context.Context, addr string, appDone <-chan struct{}, appStop *error) error {
	client, url := &http.Client{Timeout: 200 * time.Millisecond}, "http://"+control.DialAddr(addr)+"/healthz"
	for {
		select {
		case <-appDone:
			if *appStop != nil {
				return *appStop
			}
			return fmt.Errorf("assembly server stopped during startup")
		case <-ctx.Done():
			return ctx.Err()
		default:
			if resp, err := client.Get(url); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					select {
					case <-appDone:
						if *appStop != nil {
							return *appStop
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
	parent       context.Context
	cancel       context.CancelFunc
	done         chan error
	finished     chan struct{}
	mu           sync.Mutex
	stopping     bool
}

func (p *svcProgram) Start(service.Service) error {
	parent := p.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel, p.done, p.finished = cancel, make(chan error, 1), make(chan struct{})
	go func() {
		err := Run(ctx, p.home, p.config)
		p.done <- err
		close(p.finished)
		p.mu.Lock()
		stopping := p.stopping
		p.mu.Unlock()
		if stopping {
			return
		}
		requestServiceExit(err)
	}()
	return nil
}

func (p *svcProgram) Stop(service.Service) error {
	p.mu.Lock()
	p.stopping = true
	p.mu.Unlock()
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

func newService(home, configPath string, parent context.Context) (service.Service, error) {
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
	prg := &svcProgram{home: home, config: configPath, parent: parent}
	return service.New(prg, &service.Config{Name: "hbots-server", DisplayName: "HBots Server", Description: "HBots assembly server", Executable: exe, Arguments: args, Option: service.KeyValue{"UserService": true, "Restart": "on-failure", "RunWait": func() {
		if prg.parent != nil {
			select {
			case <-prg.parent.Done():
				if prg.cancel != nil {
					prg.cancel()
				}
			case <-prg.finished:
				return
			}
		}
		if prg.finished != nil {
			<-prg.finished
		}
	}}})
}

func RunForeground(ctx context.Context, home, configPath string) error {
	if service.Interactive() {
		return Run(ctx, home, configPath)
	}
	svc, err := newService(home, configPath, ctx)
	if err != nil {
		return err
	}
	return svc.Run()
}

func ControlService(home, configPath, action string) (string, error) {
	svc, err := newService(home, configPath, nil)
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
