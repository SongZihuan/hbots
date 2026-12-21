package main

import (
	"os"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/gateway"
	inbox "github.com/SongZihuan/hbots/hbots/internal/tui"
)

func newTUICmd() *cobra.Command {
	var configPath, gatewayURL string
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Open the human approval inbox against BotGate HTTP API",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !isatty.IsTerminal(os.Stdin.Fd()) || !isatty.IsTerminal(os.Stdout.Fd()) {
				return cmd.Help()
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
