package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/host"
)

func resolveServerHome(explicit string) (string, error) { return host.ResolveHome(explicit) }

func newServerCmd() *cobra.Command {
	var home, configFile string
	cmd := &cobra.Command{Use: "server", Short: "管理装配层服务端", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	cmd.PersistentFlags().StringVar(&home, "home", "", "服务端数据目录（默认 ~/.hbots/server）")
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")
	add := func(use, short string, run func(*cobra.Command, string) error) {
		cmd.AddCommand(&cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			dir, err := resolveServerHome(home)
			if err != nil {
				return err
			}
			return run(c, dir)
		}})
	}
	add("init", "初始化服务端数据目录", func(c *cobra.Command, dir string) error {
		if err := host.Init(dir); err != nil {
			return err
		}
		_, err := fmt.Fprintf(c.OutOrStdout(), "initialized %s\n", dir)
		return err
	})
	var foreground bool
	start := &cobra.Command{Use: "start", Short: "启动装配层服务端", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		host.SetVersion(version)
		dir, err := resolveServerHome(home)
		if err != nil {
			return err
		}
		if foreground {
			return host.RunForeground(c.Context(), dir, configFile)
		}
		if err := host.Spawn(c.Context(), dir, configFile); err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "started %s\n", dir)
		return err
	}}
	start.Flags().BoolVar(&foreground, "foreground", false, "在前台运行服务端进程")
	cmd.AddCommand(start)
	add("stop", "通过控制 Socket 优雅停止服务端", func(c *cobra.Command, dir string) error {
		if err := host.Halt(c.Context(), dir); err != nil {
			return err
		}
		_, err := fmt.Fprintln(c.OutOrStdout(), "stopped")
		return err
	})
	add("status", "通过控制 Socket 查询服务端状态", func(c *cobra.Command, dir string) error {
		st, err := host.Probe(c.Context(), dir)
		if err != nil {
			return err
		}
		return json.NewEncoder(c.OutOrStdout()).Encode(st)
	})
	var recoverAdmin string
	var revokeOld bool
	pairCmd := &cobra.Command{Use: "pair", Short: "向运行中的服务端申请一次性配对码", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		target := strings.TrimSpace(recoverAdmin)
		if c.Flags().Changed("recover") && target == "" {
			return fmt.Errorf("--recover 必须指定目标管理员")
		}
		dir, err := resolveServerHome(home)
		if err != nil {
			return err
		}
		res, err := host.Pair(c.Context(), dir, host.PairRequest{Recover: target, RevokeOld: revokeOld})
		if err != nil {
			return err
		}
		exp := res.ExpiresAt.UTC().Format(time.RFC3339)
		if res.Mode == "recover" {
			_, err = fmt.Fprintf(c.OutOrStdout(), "管理员恢复配对码（目标：%s [%s]，有效期至 %s，吊销旧Token=%t）：\n%s\n", res.UserName, res.UserID, exp, res.RevokeOld, res.Code)
		} else {
			_, err = fmt.Fprintf(c.OutOrStdout(), "一次性配对码（仅保留在服务端内存中，有效期至 %s）：\n%s\n", exp, res.Code)
		}
		return err
	}}
	pairCmd.Flags().StringVar(&recoverAdmin, "recover", "", "为指定的已有管理员生成恢复配对码（用户名或用户 ID）")
	pairCmd.Flags().BoolVar(&revokeOld, "revoke-old", false, "配合 --recover 使用，在恢复兑换成功后吊销该管理员的旧 Token")
	cmd.AddCommand(pairCmd)
	add("validate", "校验服务端配置与流水线", func(c *cobra.Command, dir string) error {
		if err := host.Validate(dir, configFile); err != nil {
			return err
		}
		_, err := fmt.Fprintln(c.OutOrStdout(), "校验通过：配置、密钥、工作区与流水线均合法。")
		return err
	})
	add("config", "查看已解析的非敏感服务端配置", func(c *cobra.Command, dir string) error {
		sum, err := host.ConfigSummary(dir, configFile)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "workspace=%s\naddr=%s\npipelines_dir=%s\nauth_db=%s\nsecret_db=%s\nsecret_namespace=%s\n", sum.Workspace, sum.Addr, sum.PipelinesDir, sum.AuthDBPath, sum.SecretDBPath, sum.SecretNamespace)
		if err == nil && sum.OpsAddr != "" {
			_, err = fmt.Fprintf(c.OutOrStdout(), "ops_addr=%s\n", sum.OpsAddr)
		}
		return err
	})
	svc := &cobra.Command{Use: "service", Short: "管理系统服务托管"}
	for _, action := range []string{"install", "uninstall", "start", "stop", "status"} {
		action := action
		svc.AddCommand(&cobra.Command{Use: action, Short: action + " 用户级系统服务", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			dir, err := resolveServerHome(home)
			if err != nil {
				return err
			}
			out, err := host.ControlService(dir, configFile, action)
			if err != nil {
				return err
			}
			if out != "" {
				_, err = fmt.Fprintln(c.OutOrStdout(), out)
			}
			return err
		}})
	}
	cmd.AddCommand(svc)
	return cmd
}
