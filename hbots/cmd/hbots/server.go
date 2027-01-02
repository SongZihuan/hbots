package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

// resolveServerHome 解析服务端数据目录路径。
func resolveServerHome(explicit string) (string, error) { return app.ResolveHome(explicit) }

// newServerCmd 构造 `hbots server` 命令树。
func newServerCmd() *cobra.Command {
	var home, configFile string
	cmd := &cobra.Command{
		Use:   "server",
		Short: "管理 HBots 服务端与系统用户级服务",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.PersistentFlags().StringVar(&home, "home", "", "服务端数据目录（默认 ~/.hbots/server）")
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")

	var initTemplate string
	var initForce bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "初始化服务端数据目录",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if c.Flags().Changed("template") && strings.TrimSpace(initTemplate) == "" {
				return fmt.Errorf("--template 不能为空")
			}
			dir, err := resolveServerHome(home)
			if err != nil {
				return err
			}
			res, err := app.InitWithOptions(dir, app.InitOptions{Template: initTemplate, Force: initForce})
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(c.OutOrStdout(), "initialized %s\n", dir); err != nil {
				return err
			}
			if res.Template != "" {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "已释放模板 %s（共 %d 个 .star 文件）到 %s\n", res.Template, len(res.Files), filepath.Join(dir, "pipelines"))
				if len(res.RequiredSecrets) > 0 {
					_, _ = fmt.Fprintf(c.OutOrStdout(), "所需密钥：%s（请通过 hbots ops secret set <密钥名> 注入）\n", strings.Join(res.RequiredSecrets, ", "))
				}
			}
			return nil
		},
	}
	initCmd.Flags().StringVar(&initTemplate, "template", "", "可选内置流水线模板名（如 github-pr-triage）")
	initCmd.Flags().BoolVar(&initForce, "force", false, "配合 --template 使用，覆盖目标 pipelines 目录中的同名 .star 文件")

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "在前台启动 HBots 服务端",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			app.SetVersion(version)
			dir, err := resolveServerHome(home)
			if err != nil {
				return err
			}
			return app.RunForeground(c.Context(), dir, configFile)
		},
	}

	var recoverAdmin string
	var revokeOld bool
	pairCmd := &cobra.Command{
		Use:   "pair",
		Short: "向运行中的服务端申请一次性配对码",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			target := strings.TrimSpace(recoverAdmin)
			if c.Flags().Changed("recover") && target == "" {
				return fmt.Errorf("--recover 必须指定目标管理员")
			}
			dir, err := resolveServerHome(home)
			if err != nil {
				return err
			}
			res, err := app.Pair(c.Context(), dir, app.PairRequest{Recover: target, RevokeOld: revokeOld})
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
		},
	}
	pairCmd.Flags().StringVar(&recoverAdmin, "recover", "", "为指定的已有管理员生成恢复配对码（用户名或用户 ID）")
	pairCmd.Flags().BoolVar(&revokeOld, "revoke-old", false, "配合 --recover 使用，在恢复兑换成功后吊销该管理员的旧 Token")

	svc := &cobra.Command{Use: "service", Short: "管理系统服务托管"}
	for _, action := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		action := action
		svc.AddCommand(&cobra.Command{
			Use:   action,
			Short: action + " 用户级系统服务",
			Args:  cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				dir, err := resolveServerHome(home)
				if err != nil {
					return err
				}
				out, err := app.ControlService(dir, configFile, action)
				if err != nil {
					return err
				}
				if out != "" {
					_, err = fmt.Fprintln(c.OutOrStdout(), out)
				}
				return err
			},
		})
	}

	cmd.AddCommand(initCmd, startCmd, pairCmd, svc)
	return cmd
}
