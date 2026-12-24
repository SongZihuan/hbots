package main

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
	"github.com/SongZihuan/hbots/hbots/internal/client/tui"
)

const tuiDaemonPollInterval = 5 * time.Second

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
			serverURL, token, err := f.resolveRuntime(c, true)
			if err != nil {
				return f.emitError(c, "tui", err)
			}
			sock, state, err := df.resolvePaths()
			if err != nil {
				return f.emitError(c, "tui", err)
			}
			spawnURL := ""
			if flagChanged(c, "url") {
				spawnURL = serverURL
			}
			err = launchClientWorkbench(c.Context(), f.configPath, serverURL, spawnURL, token, flagChanged(c, "token"), sock, state, df.pipeline, df.to, df.interval, f.timeout)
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
	_, serverURL, token, err := config.ResolveClient("", "", "")
	if err != nil {
		return errCLI(ExitUsage, "config_error", err.Error())
	}
	serverURL = strings.TrimSpace(serverURL)
	token = strings.TrimSpace(token)
	if serverURL == "" {
		return c.Help()
	}
	cleanURL, err := validateServerURL(serverURL)
	if err != nil {
		return errCLI(ExitUsage, "invalid_argument", err.Error())
	}
	if token == "" {
		return c.Help()
	}
	df := &clientDaemonFlags{pipeline: daemon.DefaultPipeline, interval: daemon.DefaultInterval}
	sock, state, err := df.resolvePaths()
	if err != nil {
		return err
	}
	return launchClientWorkbench(c.Context(), "", cleanURL, "", token, false, sock, state, df.pipeline, "", df.interval, httpapi.DefaultTimeout)
}

func launchClientWorkbench(ctx context.Context, cfgPath, serverURL, spawnURL, token string, tokenSet bool, sock, state, pipeline, to string, interval, timeout time.Duration) error {
	api := httpapi.New(httpapi.Config{BaseURL: serverURL, Token: token, Timeout: timeout})
	wbAPI := &tui.HTTPWorkbenchClient{API: api, Token: token, NotifyPipeline: pipeline, NotifyTo: to}
	daemonCtrl := &tui.LocalDaemonControl{
		SocketPath: sock,
		StatePath:  state,
		ScopeKey:   daemon.CursorScopeKey(serverURL, token),
		SpawnOpts: daemon.SpawnOptions{
			ConfigPath: effectiveConfigOverride(cfgPath),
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
	return runClientTUI(ctx, tui.WorkbenchOptions{
		ServerURL:    serverURL,
		API:          wbAPI,
		Daemon:       daemonCtrl,
		PollInterval: tuiDaemonPollInterval,
	})
}
