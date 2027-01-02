package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
)

// 通知守护进程的默认参数与系统托管单元标识。
const (
	DefaultDaemonPipeline  = daemon.DefaultPipeline
	DefaultDaemonInterval  = daemon.DefaultInterval
	DaemonSystemdUnitName  = daemon.SystemdUnitName
	DaemonLaunchAgentLabel = daemon.LaunchAgentLabel
)

// Notifier 发送一条原生桌面通知。
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}

// CommandRunner 执行用户级开机自启注册所需的外部命令。
type CommandRunner func(ctx context.Context, name string, args ...string) error

// DaemonServiceStatus 描述本机通知守护进程的运行状态。
type DaemonServiceStatus = daemon.ServiceStatus

// DaemonSpawnOptions 保存直接拉起后台通知守护进程的参数。
type DaemonSpawnOptions = daemon.SpawnOptions

// DaemonTestResult 描述发送测试桌面通知的结果。
type DaemonTestResult = daemon.TestResult

// DaemonAutostartResult 描述生成或安装用户级开机自启配置的结果。
type DaemonAutostartResult = daemon.AutostartResult

// DaemonOptions 保存通知守护进程子命令所需的组装参数。
type DaemonOptions struct {
	Runtime    RuntimeOptions
	SocketPath string
	StatePath  string
	Pipeline   string
	To         string
	Interval   time.Duration
	Foreground bool
	Version    string
	Stderr     io.Writer
	Notifier   Notifier
	Runner     CommandRunner
}

// ResolveDaemonPaths 解析 daemon 控制套接字与游标状态文件的有效路径。
func ResolveDaemonPaths(socketFlag, stateFlag string) (sock, state string, err error) {
	sock = strings.TrimSpace(socketFlag)
	if sock == "" {
		if sock, err = daemon.DefaultSocketPath(); err != nil {
			return "", "", NewError(ExitUsage, "config_error", fmt.Sprintf("解析控制 Socket 路径失败：%v", err))
		}
	}
	state = strings.TrimSpace(stateFlag)
	if state == "" {
		if state, err = daemon.DefaultStatePath(); err != nil {
			return "", "", NewError(ExitUsage, "config_error", fmt.Sprintf("解析游标状态路径失败：%v", err))
		}
	}
	return sock, state, nil
}

// DaemonStart 在前台运行或后台拉起通知守护进程。
func DaemonStart(ctx context.Context, opts DaemonOptions) (DaemonServiceStatus, string, error) {
	if opts.Interval <= 0 {
		return DaemonServiceStatus{}, "", NewError(ExitUsage, "invalid_argument", "--interval 必须大于 0")
	}
	rt := opts.Runtime
	rt.RequireToken = !opts.Foreground || opts.Runtime.TokenSet
	serverURL, token, err := ResolveRuntime(rt)
	if err != nil {
		return DaemonServiceStatus{}, "", err
	}
	sock, state, err := ResolveDaemonPaths(opts.SocketPath, opts.StatePath)
	if err != nil {
		return DaemonServiceStatus{}, "", err
	}
	daemon.SetVersion(opts.Version)
	if opts.Foreground {
		cfgPath := EffectiveConfigOverride(opts.Runtime.ConfigPath)
		urlFlag, urlSet := opts.Runtime.URL, opts.Runtime.URLSet
		tokFlag, tokSet := opts.Runtime.Token, opts.Runtime.TokenSet
		timeout, pipeline, to := opts.Runtime.Timeout, opts.Pipeline, opts.To
		resolveCreds := func() (string, string, error) {
			return ResolveRuntime(RuntimeOptions{
				ConfigPath:   cfgPath,
				URL:          urlFlag,
				URLSet:       urlSet,
				Token:        tokFlag,
				TokenSet:     tokSet,
				RequireToken: true,
			})
		}
		if err := daemon.RunService(ctx, daemon.ServiceOptions{
			PullerFactory: func(sURL, tok string) daemon.InboxClient {
				return approval.NewHTTPInboxClient(sURL, tok, timeout, pipeline, to)
			},
			CredentialResolver: resolveCreds,
			Notifier:           opts.Notifier,
			SocketPath:         sock,
			StatePath:          state,
			ServerURL:          serverURL,
			Token:              token,
			Interval:           opts.Interval,
			Stderr:             opts.Stderr,
		}); err != nil {
			return DaemonServiceStatus{}, "", ClassifyDaemonError(err)
		}
		return DaemonServiceStatus{State: "stopped", SocketPath: sock}, sock, nil
	}
	spawnURL := ""
	if opts.Runtime.URLSet {
		spawnURL = serverURL
	}
	st, err := daemon.Spawn(ctx, daemon.SpawnOptions{
		ConfigPath: EffectiveConfigOverride(opts.Runtime.ConfigPath),
		ServerURL:  spawnURL,
		Token:      token,
		TokenSet:   opts.Runtime.TokenSet,
		SocketPath: sock,
		StatePath:  state,
		Pipeline:   opts.Pipeline,
		To:         opts.To,
		Interval:   opts.Interval,
		Timeout:    opts.Runtime.Timeout,
	})
	if err != nil {
		return DaemonServiceStatus{}, "", ClassifyDaemonError(err)
	}
	return st, sock, nil
}

// DaemonStop 通过控制套接字停止后台通知守护进程。
func DaemonStop(ctx context.Context, socketFlag, stateFlag string) (string, error) {
	sock, _, err := ResolveDaemonPaths(socketFlag, stateFlag)
	if err != nil {
		return "", err
	}
	if err := daemon.Stop(ctx, sock); err != nil {
		return "", ClassifyDaemonError(err)
	}
	return sock, nil
}

// DaemonStatus 查询后台通知守护进程状态与当前凭据作用域下的游标位置。
func DaemonStatus(ctx context.Context, opts DaemonOptions) (DaemonServiceStatus, error) {
	sock, state, err := ResolveDaemonPaths(opts.SocketPath, opts.StatePath)
	if err != nil {
		return DaemonServiceStatus{}, err
	}
	scopeKey := ""
	rt := opts.Runtime
	rt.RequireToken = false
	if serverURL, token, rerr := ResolveRuntime(rt); rerr == nil && token != "" {
		scopeKey = daemon.CursorScopeKey(serverURL, token)
	}
	st, err := daemon.Probe(ctx, sock, state, scopeKey)
	if err != nil {
		return DaemonServiceStatus{}, ClassifyDaemonError(err)
	}
	return st, nil
}

// ProbeDaemon 探测本机通知守护进程状态（供 doctor 与 update 使用）。
func ProbeDaemon(ctx context.Context, socketPath, statePath, scopeKey string) (DaemonServiceStatus, error) {
	return daemon.Probe(ctx, socketPath, statePath, scopeKey)
}

// RestartDaemon 停止并按指定参数重新拉起后台通知守护进程。
func RestartDaemon(ctx context.Context, opts DaemonSpawnOptions) (DaemonServiceStatus, error) {
	if err := daemon.Stop(ctx, opts.SocketPath); err != nil {
		return DaemonServiceStatus{}, err
	}
	return daemon.Spawn(ctx, opts)
}

// DaemonTest 通过运行中的通知守护进程发送一条测试桌面通知。
func DaemonTest(ctx context.Context, socketFlag, stateFlag, title, body string) (DaemonTestResult, error) {
	sock, _, err := ResolveDaemonPaths(socketFlag, stateFlag)
	if err != nil {
		return DaemonTestResult{}, err
	}
	res, err := daemon.SendTest(ctx, sock, daemon.TestRequest{Title: title, Body: body})
	if err != nil {
		return DaemonTestResult{}, ClassifyDaemonError(err)
	}
	return res, nil
}

// DaemonInstall 生成并安装用户级开机自启配置。
func DaemonInstall(ctx context.Context, opts DaemonOptions) (DaemonAutostartResult, error) {
	if opts.Interval <= 0 {
		return DaemonAutostartResult{}, NewError(ExitUsage, "invalid_argument", "--interval 必须大于 0")
	}
	spec := daemon.AutostartSpec{
		ConfigPath: EffectiveConfigOverride(opts.Runtime.ConfigPath),
		SocketPath: absIfSet(opts.SocketPath),
		StatePath:  absIfSet(opts.StatePath),
		Pipeline:   opts.Pipeline,
		To:         opts.To,
		Interval:   opts.Interval,
	}
	var runner daemon.CommandRunner
	if opts.Runner != nil {
		runner = daemon.CommandRunner(opts.Runner)
	}
	res, err := daemon.InstallAutostart(ctx, spec, runner)
	if err != nil {
		return DaemonAutostartResult{}, NewError(ExitError, "install_failed", err.Error())
	}
	return res, nil
}

// ClassifyDaemonError 将 daemon 控制错误映射为稳定退出码与中文提示。
func ClassifyDaemonError(err error) error {
	switch {
	case errors.Is(err, localipc.ErrAlreadyRunning):
		return NewError(ExitError, "already_running", fmt.Sprintf("通知守护进程已在运行：%v", err))
	case errors.Is(err, localipc.ErrNotRunning):
		return NewError(ExitUnreachable, "daemon_not_running", "通知守护进程未运行：请先执行 hbots client daemon start")
	default:
		return NewError(ExitError, "daemon_error", err.Error())
	}
}

// absIfSet 在路径非空时将其归一化为绝对路径。
func absIfSet(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return p
}
