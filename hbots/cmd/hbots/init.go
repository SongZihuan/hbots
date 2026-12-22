package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/repinit"
)

func newInitCmd() *cobra.Command {
	var repo, workspace, gateway, configPath string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a repo-scoped BotGate workspace and human client config",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(repo) == "" {
				if !isatty.IsTerminal(os.Stdin.Fd()) {
					return fmt.Errorf("请通过 --repo owner/name 指定目标仓库")
				}
				_, _ = fmt.Fprint(cmd.ErrOrStderr(), "目标 GitHub 仓库 (owner/name): ")
				line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if err != nil {
					return err
				}
				repo = strings.TrimSpace(line)
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			_, err := repinit.Run(ctx, repinit.Options{
				Repo: repo, Workspace: workspace, GatewayURL: gateway, ConfigPath: configPath, Stdout: cmd.OutOrStdout(),
			})
			return err
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "Target GitHub repository as owner/name")
	cmd.Flags().StringVar(&workspace, "workspace", repinit.DefaultWorkspace, "BotGate workspace directory")
	cmd.Flags().StringVar(&gateway, "url", config.DefaultGatewayURL, "BotGate gateway URL")
	cmd.Flags().StringVar(&configPath, "config", "", "Human client config path (default ~/.hbots/config.yaml or HBOTS_CONFIG)")
	return cmd
}
