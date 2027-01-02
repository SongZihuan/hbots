package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
)

// Package-level test seams for `hbots client daemon`.
var (
	newClientDaemonNotifier = func() daemon.Notifier { return daemon.BeeepNotifier{} }
	daemonAutostartRunner   daemon.CommandRunner
)

type clientDaemonFlags struct {
	socketPath string
	statePath  string
	pipeline   string
	to         string
	interval   time.Duration
}

func newClientDaemonCmd(f *clientFlags) *cobra.Command {
	df := &clientDaemonFlags{pipeline: daemon.DefaultPipeline, interval: daemon.DefaultInterval}
	cmd := &cobra.Command{
		Use:                "daemon",
		Short:              "管理独立后台通知守护进程（start / stop / status / test / install）",
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, rawArgs []string) error {
			args, shownHelp, err := f.parseFlags(c, rawArgs, "daemon")
			if err != nil || shownHelp {
				return err
			}
			if len(args) > 0 {
				return f.emitError(c, "daemon", errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("未知子命令 %q，请运行 hbots client daemon --help 查看可用子命令", args[0])))
			}
			return c.Help()
		},
	}
	cmd.PersistentFlags().StringVar(&df.socketPath, "socket", "", "本地控制 Socket 路径（默认 ~/.hbots/daemon.sock）")
	cmd.PersistentFlags().StringVar(&df.statePath, "state-file", "", "游标状态文件路径（默认 ~/.hbots/daemon-state.json）")
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return f.emitError(c, "daemon", errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("参数错误：%v", err)))
	})

	var foreground bool
	startCmd := &cobra.Command{
		Use: "start", Short: "启动后台通知守护进程（默认后台常驻，--foreground 前台运行）",
		Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
		RunE: f.run("daemon start", func(c *cobra.Command, args []string) (any, string, error) {
			return df.doStart(c, f, args, foreground)
		}),
	}
	startCmd.Flags().BoolVar(&foreground, "foreground", false, "在前台运行通知守护进程")
	startCmd.Flags().DurationVar(&df.interval, "interval", df.interval, "轮询服务端 notify 收件箱的时间间隔")
	startCmd.Flags().StringVar(&df.pipeline, "pipeline", df.pipeline, "查询收件箱使用的服务端 query 流水线名称")
	startCmd.Flags().StringVar(&df.to, "to", "", "可选收件箱过滤目标（例如 user:<id> 或 role:<name>）")

	var testTitle, testBody string
	testCmd := &cobra.Command{
		Use: "test", Short: "通过运行中的守护进程发送一条测试桌面通知",
		Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
		RunE: f.run("daemon test", func(c *cobra.Command, args []string) (any, string, error) {
			return df.doTest(c, args, testTitle, testBody)
		}),
	}
	testCmd.Flags().StringVar(&testTitle, "title", "", "测试通知标题")
	testCmd.Flags().StringVar(&testBody, "body", "", "测试通知正文")

	installCmd := &cobra.Command{
		Use: "install", Short: "生成并安装用户级开机自启配置（launchd / systemd --user / Windows 计划任务）",
		Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
		RunE: f.run("daemon install", func(c *cobra.Command, args []string) (any, string, error) {
			return df.doInstall(c, f, args)
		}),
	}
	installCmd.Flags().DurationVar(&df.interval, "interval", df.interval, "写入自启配置的轮询间隔")
	installCmd.Flags().StringVar(&df.pipeline, "pipeline", df.pipeline, "写入自启配置的收件箱查询流水线名称")
	installCmd.Flags().StringVar(&df.to, "to", "", "写入自启配置的可选收件箱过滤目标")

	cmd.AddCommand(
		startCmd,
		&cobra.Command{Use: "stop", Short: "通过控制 Socket 优雅停止通知守护进程", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("daemon stop", df.doStop)},
		&cobra.Command{Use: "status", Short: "通过控制 Socket 查询通知守护进程状态与游标位置", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("daemon status", func(c *cobra.Command, args []string) (any, string, error) {
			return df.doStatus(c, f, args)
		})},
		testCmd,
		installCmd,
	)
	return cmd
}

func (df *clientDaemonFlags) resolvePaths() (string, string, error) {
	sock := strings.TrimSpace(df.socketPath)
	if sock == "" {
		var err error
		if sock, err = daemon.DefaultSocketPath(); err != nil {
			return "", "", errCLI(ExitUsage, "config_error", fmt.Sprintf("解析控制 Socket 路径失败：%v", err))
		}
	}
	state := strings.TrimSpace(df.statePath)
	if state == "" {
		var err error
		if state, err = daemon.DefaultStatePath(); err != nil {
			return "", "", errCLI(ExitUsage, "config_error", fmt.Sprintf("解析游标状态路径失败：%v", err))
		}
	}
	return sock, state, nil
}

func (df *clientDaemonFlags) doStart(c *cobra.Command, f *clientFlags, args []string, foreground bool) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon start 不接受位置参数")
	}
	if df.interval <= 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "--interval 必须大于 0")
	}
	requireToken := !foreground || flagChanged(c, "token")
	serverURL, token, err := f.resolveRuntime(c, requireToken)
	if err != nil {
		return nil, "", err
	}
	sock, state, err := df.resolvePaths()
	if err != nil {
		return nil, "", err
	}
	daemon.SetVersion(version)
	if foreground {
		cfgPath := effectiveConfigOverride(f.configPath)
		urlFlag, urlSet := f.url, flagChanged(c, "url")
		tokFlag, tokSet := f.token, flagChanged(c, "token")
		timeout, pipeline, to := f.timeout, df.pipeline, df.to
		resolveCreds := func() (string, string, error) {
			return resolveClientRuntime(cfgPath, urlFlag, urlSet, tokFlag, tokSet, true)
		}
		if err := daemon.RunService(c.Context(), daemon.ServiceOptions{
			PullerFactory: func(sURL, tok string) daemon.InboxClient {
				api := httpapi.New(httpapi.Config{BaseURL: sURL, Token: tok, Timeout: timeout})
				return &daemon.HTTPInboxClient{API: api, Pipeline: pipeline, To: to, Token: tok}
			},
			CredentialResolver: resolveCreds,
			Notifier:           newClientDaemonNotifier(),
			SocketPath:         sock,
			StatePath:          state,
			ServerURL:          serverURL,
			Token:              token,
			Interval:           df.interval,
			Stderr:             c.ErrOrStderr(),
		}); err != nil {
			return nil, "", classifyDaemonError(err)
		}
		return map[string]any{"state": "stopped", "socket_path": sock}, fmt.Sprintf("通知守护进程已退出（%s）", sock), nil
	}
	spawnURL := ""
	if flagChanged(c, "url") {
		spawnURL = serverURL
	}
	st, err := daemon.Spawn(c.Context(), daemon.SpawnOptions{
		ConfigPath: effectiveConfigOverride(f.configPath),
		ServerURL:  spawnURL,
		Token:      token,
		TokenSet:   flagChanged(c, "token"),
		SocketPath: sock, StatePath: state, Pipeline: df.pipeline, To: df.to,
		Interval: df.interval, Timeout: f.timeout,
	})
	if err != nil {
		return nil, "", classifyDaemonError(err)
	}
	return st, fmt.Sprintf("通知守护进程已启动（pid=%d，socket=%s，cursor=%d）", st.PID, st.SocketPath, st.Cursor), nil
}

func (df *clientDaemonFlags) doStop(c *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon stop 不接受位置参数")
	}
	sock, _, err := df.resolvePaths()
	if err != nil {
		return nil, "", err
	}
	if err := daemon.Stop(c.Context(), sock); err != nil {
		return nil, "", classifyDaemonError(err)
	}
	return map[string]any{"state": "stopped", "socket_path": sock}, fmt.Sprintf("通知守护进程已停止（%s）", sock), nil
}

func (df *clientDaemonFlags) doStatus(c *cobra.Command, f *clientFlags, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon status 不接受位置参数")
	}
	sock, state, err := df.resolvePaths()
	if err != nil {
		return nil, "", err
	}
	scopeKey := ""
	if serverURL, token, rerr := f.resolveRuntime(c, false); rerr == nil && token != "" {
		scopeKey = daemon.CursorScopeKey(serverURL, token)
	}
	st, err := daemon.Probe(c.Context(), sock, state, scopeKey)
	if err != nil {
		return nil, "", classifyDaemonError(err)
	}
	if st.State != "running" {
		return st, fmt.Sprintf("通知守护进程未运行（socket=%s，cursor=%d）", st.SocketPath, st.Cursor), nil
	}
	msg := fmt.Sprintf("通知守护进程运行中（pid=%d，cursor=%d，socket=%s）", st.PID, st.Cursor, st.SocketPath)
	if !st.LastPollAt.IsZero() {
		msg += fmt.Sprintf("，上次轮询=%s", st.LastPollAt.UTC().Format(time.RFC3339))
	}
	if st.LastError != "" {
		msg += fmt.Sprintf("，最近错误=%s", st.LastError)
	}
	return st, msg, nil
}

func (df *clientDaemonFlags) doTest(c *cobra.Command, args []string, title, body string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon test 不接受位置参数")
	}
	sock, _, err := df.resolvePaths()
	if err != nil {
		return nil, "", err
	}
	res, err := daemon.SendTest(c.Context(), sock, daemon.TestRequest{Title: title, Body: body})
	if err != nil {
		return nil, "", classifyDaemonError(err)
	}
	return res, fmt.Sprintf("已通过守护进程发送测试通知：%s", res.Title), nil
}

func (df *clientDaemonFlags) doInstall(c *cobra.Command, f *clientFlags, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon install 不接受位置参数")
	}
	if df.interval <= 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "--interval 必须大于 0")
	}
	spec := daemon.AutostartSpec{
		ConfigPath: effectiveConfigOverride(f.configPath), SocketPath: absIfSet(df.socketPath),
		StatePath: absIfSet(df.statePath), Pipeline: df.pipeline, To: df.to, Interval: df.interval,
	}
	res, err := daemon.InstallAutostart(c.Context(), spec, daemonAutostartRunner)
	if err != nil {
		return nil, "", errCLI(ExitError, "install_failed", err.Error())
	}
	msg := fmt.Sprintf("已生成用户级开机自启配置（%s）：%s\n启用方式：%s", res.Kind, res.Path, res.Command)
	if res.Registered {
		msg = fmt.Sprintf("已安装并注册用户级开机自启任务（%s）：%s", res.Kind, res.Path)
	}
	return res, msg, nil
}

func classifyDaemonError(err error) error {
	switch {
	case errors.Is(err, localipc.ErrAlreadyRunning):
		return errCLI(ExitError, "already_running", fmt.Sprintf("通知守护进程已在运行：%v", err))
	case errors.Is(err, localipc.ErrNotRunning):
		return errCLI(ExitUnreachable, "daemon_not_running", "通知守护进程未运行：请先执行 hbots client daemon start")
	default:
		return errCLI(ExitError, "daemon_error", err.Error())
	}
}

func effectiveConfigOverride(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return absIfSet(p)
	}
	envPath := strings.TrimSpace(os.Getenv("HBOTS_CONFIG"))
	if envPath == "" {
		return ""
	}
	absEnv := absIfSet(envPath)
	if home, err := os.UserHomeDir(); err == nil {
		defPath := absIfSet(filepath.Join(home, ".hbots", "config.yaml"))
		if filepath.Clean(absEnv) == filepath.Clean(defPath) {
			return ""
		}
	}
	return absEnv
}

func absIfSet(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
