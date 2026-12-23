package main

import (
	"fmt"
	"net"
	"time"

	"github.com/spf13/cobra"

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
			cfg, err := loadAssembly(cmd, configFile)
			if err != nil {
				return err
			}
			conn, dialErr := net.DialTimeout("tcp", dialAddr(cfg.Server.HTTP.Addr), 300*time.Millisecond)
			state := "stopped"
			if dialErr == nil {
				state = "running"
				_ = conn.Close()
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "status=%s addr=%s workspace=%s pipelines=%s\n", state, cfg.Server.HTTP.Addr, cfg.Workspace, cfg.Kernel.PipelinesDir)
			return nil
		}},
		&cobra.Command{Use: "config", Short: "查看已解析的非敏感服务端配置", RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadAssembly(cmd, configFile)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "workspace=%s\naddr=%s\npipelines_dir=%s\nauth_db=%s\nsecret_db=%s\nsecret_namespace=%s\n",
				cfg.Workspace, cfg.Server.HTTP.Addr, cfg.Kernel.PipelinesDir, cfg.Auth.DBPath, cfg.Secret.DBPath, cfg.Secret.Namespace)
			return nil
		}},
	)
	return cmd
}

func startAssembly(cmd *cobra.Command, configFile string) error {
	cfg, err := loadAssembly(cmd, configFile)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "starting assembly server on %s\n", cfg.Server.HTTP.Addr)
	return gateway.ServeApp(cmd.Context(), cfg)
}

func dialAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}
