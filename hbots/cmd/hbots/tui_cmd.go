package main

import (
	"fmt"
	"os"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
	inbox "github.com/SongZihuan/hbots/hbots/internal/client/tui"
)

// isTerminal reports whether fd is an interactive terminal. Tests may override it.
var isTerminal = isatty.IsTerminal

func requireInteractiveTTY() error {
	stdinTTY := isTerminal(os.Stdin.Fd())
	stdoutTTY := isTerminal(os.Stdout.Fd())
	if stdinTTY && stdoutTTY {
		return nil
	}
	return fmt.Errorf("hbots tui 需要在交互式终端中运行：stdin 和 stdout 必须都是交互式终端，不能重定向、管道，或经输出脱敏封装启动")
}

func newTUICmd() *cobra.Command {
	var configPath, gatewayURL string
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Open the human approval workbench against BotGate HTTP API",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireInteractiveTTY(); err != nil {
				return err
			}
			client, err := gateway.Open(configPath, gatewayURL)
			if err != nil {
				return err
			}
			if err := client.Healthz(cmd.Context()); err != nil {
				return err
			}
			return inbox.Run(cmd.Context(), client, client.GatewayURL())
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "Human client config path (default ~/.hbots/config.yaml or HBOTS_CONFIG)")
	cmd.Flags().StringVar(&gatewayURL, "gateway-url", "", "Override gateway_url from client config")
	return cmd
}
