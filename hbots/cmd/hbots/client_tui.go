package main

import (
	"os"

	"github.com/spf13/cobra"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/tui"
)

// Package-level test seams for `hbots client tui` and bare `hbots` quick entry.
var (
	isTTY        = func() bool { return isTerminal(os.Stdin.Fd()) && isTerminal(os.Stdout.Fd()) }
	runClientTUI = tui.RunWorkbench
)

func newClientTUICmd(f *clientFlags) *cobra.Command {
	df := &clientDaemonFlags{pipeline: daemon.DefaultPipeline, interval: daemon.DefaultInterval}
	cmd := &cobra.Command{
		Use:                "tui",
		Short:              "启动审批工作台 TUI（待审工单、通知收件箱与 daemon 操控）",
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, rawArgs []string) error {
			args, shownHelp, err := f.parseFlags(c, rawArgs, "tui")
			if err != nil || shownHelp {
				return err
			}
			if len(args) > 0 {
				return f.emitError(c, "tui", errCLI(ExitUsage, "invalid_argument", "tui 不接受位置参数"))
			}
			if df.interval <= 0 {
				return f.emitError(c, "tui", errCLI(ExitUsage, "invalid_argument", "--interval 必须大于 0"))
			}
			if !isTTY() {
				return f.emitError(c, "tui", errCLI(ExitUsage, "non_interactive", "hbots client tui 需要在交互式终端中运行：stdin 和 stdout 必须都是交互式终端"))
			}
			err = clientapp.LaunchWorkbench(c.Context(), clientapp.TUIOptions{
				Runtime:    f.runtimeOpts(c, true),
				SocketPath: df.socketPath,
				StatePath:  df.statePath,
				Pipeline:   df.pipeline,
				To:         df.to,
				Interval:   df.interval,
				RunFunc:    runClientTUI,
			})
			if err != nil {
				return f.emitError(c, "tui", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&df.socketPath, "socket", "", "本地控制 Socket 路径（默认 ~/.hbots/daemon.sock）")
	cmd.Flags().StringVar(&df.statePath, "state-file", "", "游标状态文件路径（默认 ~/.hbots/daemon-state.json）")
	cmd.Flags().StringVar(&df.pipeline, "pipeline", df.pipeline, "查询收件箱使用的服务端 query 流水线名称")
	cmd.Flags().StringVar(&df.to, "to", "", "可选收件箱过滤目标（例如 user:<id> 或 role:<name>）")
	cmd.Flags().DurationVar(&df.interval, "interval", df.interval, "通过 TUI 启动守护进程时的轮询间隔")
	return cmd
}

func launchBareTUI(c *cobra.Command) error {
	if !isTTY() {
		return c.Help()
	}
	launched, err := clientapp.TryRunBareTUI(c.Context(), runClientTUI)
	if err != nil {
		return err
	}
	if !launched {
		return c.Help()
	}
	return nil
}
