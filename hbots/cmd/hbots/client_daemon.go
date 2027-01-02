package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
)

// 供 `hbots client daemon` 单元测试覆写的包级接缝变量。
var (
	newClientDaemonNotifier func() clientapp.Notifier
	daemonAutostartRunner   clientapp.CommandRunner
)

// clientDaemonFlags 保存通知守护进程相关子命令的共享标志值。
type clientDaemonFlags struct {
	socketPath string
	statePath  string
	pipeline   string
	to         string
	interval   time.Duration
}

// options 将命令行标志组装为 [clientapp.DaemonOptions]。
func (df *clientDaemonFlags) options(c *cobra.Command, f *clientFlags, foreground bool) clientapp.DaemonOptions {
	var notifier clientapp.Notifier
	if newClientDaemonNotifier != nil {
		notifier = newClientDaemonNotifier()
	}
	return clientapp.DaemonOptions{
		Runtime:    f.runtimeOpts(c, false),
		SocketPath: df.socketPath,
		StatePath:  df.statePath,
		Pipeline:   df.pipeline,
		To:         df.to,
		Interval:   df.interval,
		Foreground: foreground,
		Version:    version,
		Stderr:     c.ErrOrStderr(),
		Notifier:   notifier,
		Runner:     daemonAutostartRunner,
	}
}

// newClientDaemonCmd 构造 `hbots client daemon` 命令树。
func newClientDaemonCmd(f *clientFlags) *cobra.Command {
	df := &clientDaemonFlags{pipeline: clientapp.DefaultDaemonPipeline, interval: clientapp.DefaultDaemonInterval}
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
			if len(args) > 0 {
				return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon start 不接受位置参数")
			}
			st, sock, err := clientapp.DaemonStart(c.Context(), df.options(c, f, foreground))
			if err != nil {
				return nil, "", err
			}
			if foreground {
				return map[string]any{"state": "stopped", "socket_path": sock}, fmt.Sprintf("通知守护进程已退出（%s）", sock), nil
			}
			return st, fmt.Sprintf("通知守护进程已启动（pid=%d，socket=%s，cursor=%d）", st.PID, st.SocketPath, st.Cursor), nil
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
			if len(args) > 0 {
				return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon test 不接受位置参数")
			}
			res, err := clientapp.DaemonTest(c.Context(), df.socketPath, df.statePath, testTitle, testBody)
			if err != nil {
				return nil, "", err
			}
			return res, fmt.Sprintf("已通过守护进程发送测试通知：%s", res.Title), nil
		}),
	}
	testCmd.Flags().StringVar(&testTitle, "title", "", "测试通知标题")
	testCmd.Flags().StringVar(&testBody, "body", "", "测试通知正文")

	installCmd := &cobra.Command{
		Use: "install", Short: "生成并安装用户级开机自启配置（launchd / systemd --user / Windows 计划任务）",
		Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
		RunE: f.run("daemon install", func(c *cobra.Command, args []string) (any, string, error) {
			if len(args) > 0 {
				return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon install 不接受位置参数")
			}
			res, err := clientapp.DaemonInstall(c.Context(), df.options(c, f, false))
			if err != nil {
				return nil, "", err
			}
			msg := fmt.Sprintf("已生成用户级开机自启配置（%s）：%s\n启用方式：%s", res.Kind, res.Path, res.Command)
			if res.Registered {
				msg = fmt.Sprintf("已安装并注册用户级开机自启任务（%s）：%s", res.Kind, res.Path)
			}
			return res, msg, nil
		}),
	}
	installCmd.Flags().DurationVar(&df.interval, "interval", df.interval, "写入自启配置的轮询间隔")
	installCmd.Flags().StringVar(&df.pipeline, "pipeline", df.pipeline, "写入自启配置的收件箱查询流水线名称")
	installCmd.Flags().StringVar(&df.to, "to", "", "写入自启配置的可选收件箱过滤目标")

	cmd.AddCommand(
		startCmd,
		&cobra.Command{Use: "stop", Short: "通过控制 Socket 优雅停止通知守护进程", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("daemon stop", func(c *cobra.Command, args []string) (any, string, error) {
			if len(args) > 0 {
				return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon stop 不接受位置参数")
			}
			sock, err := clientapp.DaemonStop(c.Context(), df.socketPath, df.statePath)
			if err != nil {
				return nil, "", err
			}
			return map[string]any{"state": "stopped", "socket_path": sock}, fmt.Sprintf("通知守护进程已停止（%s）", sock), nil
		})},
		&cobra.Command{Use: "status", Short: "通过控制 Socket 查询通知守护进程状态与游标位置", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("daemon status", func(c *cobra.Command, args []string) (any, string, error) {
			if len(args) > 0 {
				return nil, "", errCLI(ExitUsage, "invalid_argument", "daemon status 不接受位置参数")
			}
			st, err := clientapp.DaemonStatus(c.Context(), df.options(c, f, false))
			if err != nil {
				return nil, "", err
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
		})},
		testCmd,
		installCmd,
	)
	return cmd
}
