package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

// newDaemonNotifier creates the notification backend. Tests may override it.
var newDaemonNotifier = daemon.DefaultNotifier

func newDaemonCmd() *cobra.Command {
	var configPath, gatewayURL, statePath string
	interval, once := daemon.DefaultInterval, false
	cmd := &cobra.Command{Use: "daemon", Short: "Run the local client daemon that polls BotGate Inbox and sends deduplicated OS notifications", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if interval <= 0 {
			return fmt.Errorf("--interval 必须大于 0")
		}
		client, err := gateway.Open(configPath, gatewayURL)
		if err != nil {
			return err
		}
		return daemon.Run(cmd.Context(), daemon.Options{
			Puller: client, Notifier: newDaemonNotifier(cmd.ErrOrStderr()),
			StatePath: statePath, Interval: interval, Once: once, Stderr: cmd.ErrOrStderr(),
		})
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Human client config path (default ~/.hbots/config.yaml or HBOTS_CONFIG)")
	cmd.Flags().StringVar(&gatewayURL, "gateway-url", "", "Override gateway_url from client config")
	cmd.Flags().DurationVar(&interval, "interval", daemon.DefaultInterval, "Polling interval for Inbox checks")
	cmd.Flags().BoolVar(&once, "once", false, "Pull Inbox once and exit")
	cmd.Flags().StringVar(&statePath, "state-file", "", "Dedup state file path (default ~/.hbots/daemon-state.json)")
	return cmd
}
