package app

import (
	"context"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/tui"
)

// TUIDaemonPollInterval 是 TUI 工作台刷新本机守护进程状态的默认间隔。
const TUIDaemonPollInterval = 5 * time.Second

// WorkbenchOptions 保存启动审批工作台 TUI 所需的界面运行选项。
type WorkbenchOptions = tui.WorkbenchOptions

// WorkbenchRunner 运行审批工作台 TUI。
type WorkbenchRunner func(context.Context, WorkbenchOptions) error

// TUIOptions 保存启动审批工作台 TUI 所需的装配参数。
type TUIOptions struct {
	Runtime    RuntimeOptions
	SocketPath string
	StatePath  string
	Pipeline   string
	To         string
	Interval   time.Duration
	RunFunc    WorkbenchRunner
}

// LaunchWorkbench 装配审批客户端与本机 daemon 控制器并运行工作台 TUI。
func LaunchWorkbench(ctx context.Context, opts TUIOptions) error {
	if opts.Interval <= 0 {
		return NewError(ExitUsage, "invalid_argument", "--interval 必须大于 0")
	}
	rt := opts.Runtime
	rt.RequireToken = true
	serverURL, token, err := ResolveRuntime(rt)
	if err != nil {
		return err
	}
	sock, state, err := ResolveDaemonPaths(opts.SocketPath, opts.StatePath)
	if err != nil {
		return err
	}
	spawnURL := ""
	if opts.Runtime.URLSet {
		spawnURL = serverURL
	}
	return launchPreparedWorkbench(ctx, opts.Runtime.ConfigPath, serverURL, spawnURL, token, opts.Runtime.TokenSet, sock, state, opts.Pipeline, opts.To, opts.Interval, opts.Runtime.Timeout, opts.RunFunc)
}

// TryRunBareTUI 尝试在交互式终端且已配置有效客户端凭据时直接打开审批工作台。
// 若尚未配置地址或令牌则返回 launched=false, err=nil，由调用方改为显示帮助信息。
func TryRunBareTUI(ctx context.Context, runFunc WorkbenchRunner) (launched bool, err error) {
	_, serverURL, token, err := resolveBareRuntime()
	if err != nil {
		return false, err
	}
	if serverURL == "" || token == "" {
		return false, nil
	}
	sock, state, err := ResolveDaemonPaths("", "")
	if err != nil {
		return false, err
	}
	return true, launchPreparedWorkbench(ctx, "", serverURL, "", token, false, sock, state, daemon.DefaultPipeline, "", daemon.DefaultInterval, DefaultTimeout, runFunc)
}

// resolveBareRuntime 解析裸命令快捷入口所需的服务端地址与用户令牌。
func resolveBareRuntime() (cfgPath, cleanURL, token string, err error) {
	serverURL, token, err := ResolveRuntime(RuntimeOptions{RequireToken: false})
	if err != nil {
		return "", "", "", err
	}
	return "", strings.TrimSpace(serverURL), strings.TrimSpace(token), nil
}

// launchPreparedWorkbench 装配审批工作台依赖并启动 TUI 主循环。
func launchPreparedWorkbench(
	ctx context.Context,
	cfgPath, serverURL, spawnURL, token string,
	tokenSet bool,
	sock, state, pipeline, to string,
	interval, timeout time.Duration,
	runFunc WorkbenchRunner,
) error {
	wbAPI := approval.NewHTTPWorkbenchClient(serverURL, token, timeout, pipeline, to)
	daemonCtrl := &tui.LocalDaemonControl{
		SocketPath: sock,
		StatePath:  state,
		ScopeKey:   daemon.CursorScopeKey(serverURL, token),
		SpawnOpts: daemon.SpawnOptions{
			ConfigPath: EffectiveConfigOverride(cfgPath),
			ServerURL:  spawnURL,
			Token:      token,
			TokenSet:   tokenSet,
			SocketPath: sock,
			StatePath:  state,
			Pipeline:   pipeline,
			To:         to,
			Interval:   interval,
			Timeout:    timeout,
		},
	}
	if runFunc == nil {
		runFunc = tui.RunWorkbench
	}
	return runFunc(ctx, tui.WorkbenchOptions{
		ServerURL:    serverURL,
		API:          wbAPI,
		Daemon:       daemonCtrl,
		PollInterval: TUIDaemonPollInterval,
	})
}
