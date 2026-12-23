package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/control"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

func newServerCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "server", Short: "启动或查看装配层服务端", RunE: func(cmd *cobra.Command, _ []string) error {
		return startAssembly(cmd, configFile)
	}}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")
	cmd.AddCommand(
		&cobra.Command{Use: "start", Short: "启动装配层服务端（/healthz 与 /mcp）", RunE: func(cmd *cobra.Command, _ []string) error {
			return startAssembly(cmd, configFile)
		}},
		&cobra.Command{Use: "status", Short: "查看服务端监听状态", RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := control.Open(configFile)
			if err != nil {
				return err
			}
			st := svc.Status()
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "status=%s addr=%s workspace=%s pipelines=%s\n", st.State, st.Addr, st.Workspace, st.PipelinesDir)
			return nil
		}},
		&cobra.Command{Use: "config", Short: "查看已解析的非敏感服务端配置", RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := control.Open(configFile)
			if err != nil {
				return err
			}
			sum := svc.ConfigSummary()
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "workspace=%s\naddr=%s\npipelines_dir=%s\nauth_db=%s\nsecret_db=%s\nsecret_namespace=%s\n",
				sum.Workspace, sum.Addr, sum.PipelinesDir, sum.AuthDBPath, sum.SecretDBPath, sum.SecretNamespace)
			return nil
		}},
	)
	return cmd
}

func startAssembly(cmd *cobra.Command, configFile string) error {
	cfg, err := control.LoadConfig(configFile)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "starting assembly server on %s\n", cfg.Server.HTTP.Addr)
	return gateway.ServeApp(cmd.Context(), cfg)
}
