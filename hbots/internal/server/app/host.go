package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/control"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/templates"
)

// ConfigView 是已解析的非敏感服务端配置摘要（阶段三随 control 一并移除）。
type ConfigView = control.ServerConfigSummary

// ConfigSummary 读取并返回非敏感服务端配置摘要（阶段三随 control 一并移除）。
func ConfigSummary(home, configPath string) (ConfigView, error) {
	svc, err := control.Open(ConfigPath(home, configPath))
	if err != nil {
		return ConfigView{}, err
	}
	return svc.ConfigSummary(), nil
}

// Status 是本机 control.sock 的 GET /status 响应结构。
type Status struct {
	OK        bool      `json:"ok"`
	State     string    `json:"state"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Home      string    `json:"home"`
	Addr      string    `json:"addr,omitempty"`
	OpsAddr   string    `json:"ops_addr,omitempty"`
	Version   string    `json:"version,omitempty"`
}

// PairRequest 是本机配对码签发请求。
type PairRequest = commonopsapi.PairIssueRequest

// PairResult 是本机配对码签发结果。
type PairResult = commonopsapi.PairIssueResponse

// InitOptions 配置服务端数据目录初始化。
type InitOptions struct {
	Template string
	Force    bool
}

// InitResult 描述 [InitWithOptions] 释放的内置模板结果。
type InitResult struct {
	Template        string
	Files           []string
	RequiredSecrets []string
}

var executablePath = os.Executable

// ResolveHome 返回服务端数据目录绝对路径；explicit 为空时默认 ~/.hbots/server。
func ResolveHome(explicit string) (string, error) { return config.ResolveHome(explicit) }

// DefaultHome 返回默认服务端数据目录 ~/.hbots/server 的绝对路径。
func DefaultHome() (string, error) { return config.DefaultHome() }

// SocketPath 返回服务端数据目录下的本机控制套接字路径 control.sock。
func SocketPath(home string) string { return filepath.Join(home, "control.sock") }

// ConfigPath 返回服务端配置文件路径。
func ConfigPath(home, explicit string) string { return config.ConfigPath(home, explicit) }

// SetVersion 设置服务端对外报告的构建版本号。
func SetVersion(v string) { config.SetVersion(v) }

// DialAddr 将通配监听地址（如 :8080、0.0.0.0:8080）转换为回环拨号地址。
func DialAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func ipcClient(home string) *localipc.Client { return localipc.NewClient(SocketPath(home), 0) }

// InitWithOptions 初始化服务端数据目录，并可选释放内置官方流水线模板。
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

// Init 创建服务端目录结构、32 字节密钥文件与最小默认 config.yaml（幂等，不覆盖已有文件）。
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

// Validate 离线校验服务端配置、密钥、工作区与流水线。
func Validate(home, configPath string) error { return Check(ConfigPath(home, configPath)) }

// Probe 通过本机 control.sock 探测运行中的服务端状态。
func Probe(ctx context.Context, home string) (Status, error) {
	var st Status
	err := ipcClient(home).DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	if errors.Is(err, localipc.ErrNotRunning) {
		return Status{State: "stopped", Home: home}, nil
	}
	if st.Home == "" {
		st.Home = home
	}
	return st, err
}

// Halt 通过本机 control.sock 请求运行中的服务端优雅停止并等待退出。
func Halt(ctx context.Context, home string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ipcClient(home).Stop(ctx); err != nil {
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

// Pair 通过本机 control.sock 向运行中的服务端申请一次性管理员配对码。
func Pair(ctx context.Context, home string, req PairRequest) (PairResult, error) {
	if req.RevokeOld && strings.TrimSpace(req.Recover) == "" {
		return PairResult{}, opsapi.ErrPairRevokeRequiresRecover
	}
	var res PairResult
	return res, ipcClient(home).DoJSON(ctx, http.MethodPost, "/pair", req, &res)
}

// Run 加载配置、装配服务端并通过 suture/v4 托管本机 IPC、HTTP 端口与内核直至停止。
func Run(ctx context.Context, home, configPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := config.LoadFile(ConfigPath(home, configPath))
	if err != nil {
		return err
	}
	hosted, err := New(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = hosted.Close() }()
	err = hosted.ServeWithOptions(ctx, ServeOptions{
		SocketPath: SocketPath(home),
		Home:       home,
		Version:    config.Version(),
	})
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return nil
	}
	return err
}

// Spawn 在后台拉起服务端进程并等待其就绪（阶段三随旧命令精简移除）。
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
