package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/ops"
	"github.com/SongZihuan/hbots/templates"
)

type opsFlags struct {
	configPath, opsURL, opsToken string
	timeout                      time.Duration
}

func (f *opsFlags) withClient(requireToken bool, fn func(*cobra.Command, []string, *ops.Client, string, string) error) func(*cobra.Command, []string) error {
	return func(c *cobra.Command, args []string) error {
		cfgPath, opsURL, opsToken, err := config.ResolveOps(f.configPath, f.opsURL, f.opsToken)
		if err != nil {
			return err
		}
		if requireToken && opsToken == "" {
			return fmt.Errorf("缺少管理员 Token：请先运行 hbots ops pair，或通过 --ops-token / HBOTS_OPS_TOKEN 指定")
		}
		cl, err := ops.New(opsURL, opsToken, f.timeout)
		if err != nil {
			return err
		}
		return fn(c, args, cl, cfgPath, opsURL)
	}
}

func (f *opsFlags) run(fn func(*cobra.Command, []string, *ops.Client) error) func(*cobra.Command, []string) error {
	return f.withClient(true, func(c *cobra.Command, args []string, cl *ops.Client, _, _ string) error { return fn(c, args, cl) })
}

func (f *opsFlags) oneArg(use, short, flagName, flagUsage, missing string, fn func(*cobra.Command, *ops.Client, string) error) *cobra.Command {
	var val string
	sub := &cobra.Command{Use: use, Short: short, Args: cobra.MaximumNArgs(1), RunE: f.run(func(c *cobra.Command, args []string, cl *ops.Client) error {
		v, err := pickArg(args, val, missing)
		if err != nil {
			return err
		}
		return fn(c, cl, v)
	})}
	sub.Flags().StringVar(&val, flagName, "", flagUsage)
	return sub
}

func newOpsCmd() *cobra.Command {
	f := &opsFlags{timeout: ops.DefaultTimeout}
	cmd := &cobra.Command{Use: "ops", Short: "远程运维与管理服务端", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	cmd.PersistentFlags().StringVarP(&f.configPath, "config", "c", "", "共享客户端配置路径（默认 ~/.hbots/config.yaml，可用 HBOTS_CONFIG 覆盖）")
	cmd.PersistentFlags().StringVar(&f.opsURL, "ops-url", "", "服务端 Ops 地址（优先级高于 HBOTS_OPS_URL 与配置文件）")
	cmd.PersistentFlags().StringVar(&f.opsToken, "ops-token", "", "管理员 Ops Token（优先级高于 HBOTS_OPS_TOKEN 与配置文件）")
	cmd.PersistentFlags().DurationVar(&f.timeout, "timeout", f.timeout, "HTTP 请求超时时间")

	var pairCode, pairName string
	pair := &cobra.Command{Use: "pair [code]", Short: "提交配对码换取管理员 Token 并写入共享配置", Args: cobra.MaximumNArgs(1), RunE: f.withClient(false, func(c *cobra.Command, args []string, cl *ops.Client, cfgPath, opsURL string) error {
		code, err := pickArg(args, pairCode, "配对码（请传入位置参数或 --code）")
		if err != nil {
			return err
		}
		if err := config.CheckWritable(cfgPath); err != nil {
			return fmt.Errorf("配对前检查客户端配置路径失败（未消费配对码）：%w", err)
		}
		res, err := cl.Pair(c.Context(), code, pairName)
		if err != nil {
			return err
		}
		if strings.TrimSpace(res.Token) == "" {
			return fmt.Errorf("服务端未返回有效管理员 Token")
		}
		if err := config.SaveOps(cfgPath, opsURL, res.Token); err != nil {
			return fmt.Errorf(
				"服务端配对已成功，但写入本地配置文件失败（%s）：%w\n"+
					"配对信息：user_id=%s name=%s token_id=%s\n"+
					"请立即妥善保存管理员 Token（不会再次显示）：\n%s\n"+
					"恢复指引：请手动将 ops_url（%s）与 ops_token 写入 %s（权限 0600），或通过环境变量 HBOTS_OPS_URL / HBOTS_OPS_TOKEN 使用。",
				cfgPath, err,
				res.User.ID, res.User.Name, res.TokenID,
				res.Token,
				opsURL, cfgPath,
			)
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "配对成功：user_id=%s name=%s token_id=%s\n已保存管理员凭据到 %s（权限 0600）\n", res.User.ID, res.User.Name, res.TokenID, cfgPath)
		if res.RevokedOldTokens > 0 {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "已吊销旧 Token 数量：%d\n", res.RevokedOldTokens)
		}
		return nil
	})}
	pair.Flags().StringVar(&pairCode, "code", "", "一次性配对码")
	pair.Flags().StringVar(&pairName, "name", "", "首次配对管理员名称（可选）")

	status := &cobra.Command{Use: "status", Short: "查看远端服务端状态", Args: cobra.NoArgs, RunE: f.run(func(c *cobra.Command, _ []string, cl *ops.Client) error {
		st, err := cl.Status(c.Context())
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "status=%s\nversion=%s\nstarted_at=%s\naddr=%s\n", st.Status, st.Version, st.StartedAt.UTC().Format(time.RFC3339), st.Addr)
		if st.OpsAddr != "" {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "ops_addr=%s\n", st.OpsAddr)
		}
		if st.SealPublicKey != "" {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "seal_public_key=%s\n", st.SealPublicKey)
		}
		return nil
	})}

	cmd.AddCommand(pair, status, newOpsAuthCmd(f), newOpsSecretCmd(f), newOpsPipelineCmd(f), newOpsNotifyCmd(f))
	return cmd
}

func newOpsAuthCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "远程管理身份认证（用户、Token 与 OAuth 会话）", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	cmd.AddCommand(newOpsUserCmd(f), newOpsOAuthCmd(f))
	return cmd
}

func newOpsNotifyCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "notify", Short: "远程管理通知与出站 Webhook", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	cmd.AddCommand(newOpsWebhookCmd(f))
	return cmd
}

func newOpsOAuthCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "oauth", Short: "远程管理 OAuth 授权与活跃会话", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	grant := f.oneArg("grant [user_id_or_name]", "为指定用户签发一次性 OAuth 授权码", "user", "目标用户名或用户 ID", "目标用户（请传入位置参数或 --user）", func(c *cobra.Command, cl *ops.Client, target string) error {
		res, err := cl.IssueOAuthGrant(c.Context(), target)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "一次性 OAuth 授权码（绑定用户：%s [%s]，有效期至 %s）：\n%s\n", res.Username, res.UserID, res.ExpiresAt.UTC().Format(time.RFC3339), res.Code)
		return err
	})
	listSessions := f.oneArg("list-sessions [user_id]", "列出用户的活跃 OAuth 会话（不含明文）", "id", "用户 ID", "用户 ID（请传入位置参数或 --id）", func(c *cobra.Command, cl *ops.Client, id string) error {
		items, err := cl.ListOAuthSessions(c.Context(), id)
		for _, it := range items {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "family_id=%s client_id=%s user_id=%s scope=%s expires_at=%s\n", it.FamilyID, it.ClientID, it.UserID, it.Scope, it.ExpiresAt.UTC().Format(time.RFC3339))
		}
		return err
	})
	var revokeUID, revokeFID string
	revokeSession := &cobra.Command{Use: "revoke-session [user_id] [family_id]", Short: "吊销指定用户的 OAuth 会话", Args: cobra.MaximumNArgs(2), RunE: f.run(func(c *cobra.Command, args []string, cl *ops.Client) error {
		uid, fid := strings.TrimSpace(revokeUID), strings.TrimSpace(revokeFID)
		for _, a := range args {
			if uid == "" {
				uid = strings.TrimSpace(a)
			} else if fid == "" {
				fid = strings.TrimSpace(a)
			}
		}
		if uid == "" || fid == "" {
			return fmt.Errorf("吊销 OAuth 会话必须提供用户 ID 与会话 Family ID（位置参数或 --user-id / --family-id）")
		}
		if err := cl.RevokeOAuthSession(c.Context(), uid, fid); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已吊销 OAuth 会话 %s（user_id=%s）。\n", fid, uid)
		return nil
	})}
	revokeSession.Flags().StringVar(&revokeUID, "user-id", "", "用户 ID")
	revokeSession.Flags().StringVar(&revokeFID, "family-id", "", "OAuth 会话 Family ID")
	cmd.AddCommand(grant, listSessions, revokeSession)
	return cmd
}

func newOpsUserCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "user", Short: "远程管理用户与 Token", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	printUser := func(w io.Writer, u ops.User, err error) error {
		if err == nil {
			_, _ = fmt.Fprintf(w, "id=%s name=%s status=%s roles=%s\n", u.ID, u.Name, u.Status, strings.Join(u.Roles, ","))
		}
		return err
	}
	var createName, revokeUID, revokeTID string
	var createRoles, setRolesList []string
	create := &cobra.Command{Use: "create", Short: "创建用户", Args: cobra.NoArgs, RunE: f.run(func(c *cobra.Command, _ []string, cl *ops.Client) error {
		roles := cleanRoles(createRoles)
		if strings.TrimSpace(createName) == "" || len(roles) == 0 {
			return fmt.Errorf("创建用户必须指定 --name 和至少一个 --role")
		}
		u, err := cl.CreateUser(c.Context(), createName, roles)
		return printUser(c.OutOrStdout(), u, err)
	})}
	create.Flags().StringVar(&createName, "name", "", "用户名")
	create.Flags().StringSliceVar(&createRoles, "role", nil, "角色（可重复）")

	list := &cobra.Command{Use: "list", Short: "列出用户", Args: cobra.NoArgs, RunE: f.run(func(c *cobra.Command, _ []string, cl *ops.Client) error {
		users, err := cl.ListUsers(c.Context())
		for _, u := range users {
			_ = printUser(c.OutOrStdout(), u, nil)
		}
		return err
	})}
	setRoles := f.oneArg("set-roles [user_id]", "设置用户角色", "id", "用户 ID", "用户 ID（请传入位置参数或 --id）", func(c *cobra.Command, cl *ops.Client, id string) error {
		roles := cleanRoles(setRolesList)
		if len(roles) == 0 {
			return fmt.Errorf("设置角色必须指定至少一个 --role")
		}
		u, err := cl.SetUserRoles(c.Context(), id, roles)
		return printUser(c.OutOrStdout(), u, err)
	})
	setRoles.Flags().StringSliceVar(&setRolesList, "role", nil, "角色（可重复）")

	revoke := &cobra.Command{Use: "revoke-token [user_id] [token_id]", Short: "吊销指定用户的 Token", Args: cobra.MaximumNArgs(2), RunE: f.run(func(c *cobra.Command, args []string, cl *ops.Client) error {
		uid, tid := strings.TrimSpace(revokeUID), strings.TrimSpace(revokeTID)
		for _, a := range args {
			if uid == "" {
				uid = strings.TrimSpace(a)
			} else if tid == "" {
				tid = strings.TrimSpace(a)
			}
		}
		if uid == "" || tid == "" {
			return fmt.Errorf("吊销 Token 必须提供用户 ID 与 Token ID（位置参数或 --user-id / --token-id）")
		}
		if err := cl.RevokeToken(c.Context(), uid, tid); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已吊销 Token %s（user_id=%s）。\n", tid, uid)
		return nil
	})}
	revoke.Flags().StringVar(&revokeUID, "user-id", "", "用户 ID")
	revoke.Flags().StringVar(&revokeTID, "token-id", "", "Token ID")

	cmd.AddCommand(create, list, setRoles,
		f.oneArg("freeze [user_id]", "冻结用户", "id", "用户 ID", "用户 ID（请传入位置参数或 --id）", func(c *cobra.Command, cl *ops.Client, id string) error {
			u, err := cl.FreezeUser(c.Context(), id)
			return printUser(c.OutOrStdout(), u, err)
		}),
		f.oneArg("unfreeze [user_id]", "解冻用户", "id", "用户 ID", "用户 ID（请传入位置参数或 --id）", func(c *cobra.Command, cl *ops.Client, id string) error {
			u, err := cl.UnfreezeUser(c.Context(), id)
			return printUser(c.OutOrStdout(), u, err)
		}),
		f.oneArg("issue-token [user_id]", "为用户签发 Token（明文仅显示一次）", "id", "用户 ID", "用户 ID（请传入位置参数或 --id）", func(c *cobra.Command, cl *ops.Client, id string) error {
			tok, err := cl.IssueToken(c.Context(), id)
			if err == nil {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "已签发 Token（仅显示一次，请立即保存）：\n  id=%s user_id=%s\n%s\n", tok.ID, tok.UserID, tok.Token)
			}
			return err
		}),
		f.oneArg("list-tokens [user_id]", "列出用户 Token 元信息（不含明文）", "id", "用户 ID", "用户 ID（请传入位置参数或 --id）", func(c *cobra.Command, cl *ops.Client, id string) error {
			items, err := cl.ListTokens(c.Context(), id)
			for _, it := range items {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "id=%s user_id=%s created_at=%s revoked=%t\n", it.ID, it.UserID, it.CreatedAt.UTC().Format(time.RFC3339), it.Revoked)
			}
			return err
		}),
		revoke,
	)
	return cmd
}

func newOpsSecretCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "secret", Short: "远程管理密钥（客户端公钥密封上传，不回显明文）", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	var valueFile string
	set := f.oneArg("set [name]", "用服务端公钥密封并写入密钥（值来自 stdin 或 --value-file）", "name", "密钥名", "密钥名（请传入位置参数或 --name）", func(c *cobra.Command, cl *ops.Client, name string) error {
		val, err := readSecretValue(c, valueFile)
		if err != nil {
			return err
		}
		if err := cl.SetSecret(c.Context(), name, val); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已密封并写入密钥 %s\n", name)
		return nil
	})
	set.Flags().StringVar(&valueFile, "value-file", "", "从文件读取密钥值")
	list := &cobra.Command{Use: "list", Short: "列出密钥名", Args: cobra.NoArgs, RunE: f.run(func(c *cobra.Command, _ []string, cl *ops.Client) error {
		names, err := cl.ListSecrets(c.Context())
		for _, item := range names {
			_, _ = fmt.Fprintln(c.OutOrStdout(), item)
		}
		return err
	})}
	del := f.oneArg("delete [name]", "删除密钥", "name", "密钥名", "密钥名（请传入位置参数或 --name）", func(c *cobra.Command, cl *ops.Client, name string) error {
		if err := cl.DeleteSecret(c.Context(), name); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已删除密钥 %s\n", name)
		return nil
	})
	cmd.AddCommand(set, list, del)
	return cmd
}

func newOpsPipelineCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "pipeline", Short: "管理与推送流水线（list/check/push/get/delete/template）", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	list := &cobra.Command{Use: "list", Short: "列出远端已加载流水线", Args: cobra.NoArgs, RunE: f.run(func(c *cobra.Command, _ []string, cl *ops.Client) error {
		items, err := cl.ListPipelines(c.Context())
		for _, p := range items {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "name=%s kind=%s mode=%s file=%s\n", p.Name, p.Kind, p.Mode, p.FileName)
		}
		return err
	})}
	var chkName, chkFile, pushName, pushFile, getOut string
	check := &cobra.Command{Use: "check [file]", Short: "远端校验流水线脚本（不落盘、不热加载）", Args: cobra.MaximumNArgs(1), RunE: f.run(func(c *cobra.Command, args []string, cl *ops.Client) error {
		filePath := strings.TrimSpace(chkFile)
		if filePath == "" && len(args) == 1 {
			filePath = strings.TrimSpace(args[0])
		}
		content, fileName, err := readPipelineSource(c, filePath)
		if err != nil {
			return err
		}
		if strings.TrimSpace(chkName) != "" || !strings.EqualFold(filepath.Ext(fileName), ".star") {
			fileName = ""
		}
		p, err := cl.CheckPipeline(c.Context(), chkName, fileName, content)
		if err == nil {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "流水线检查通过：name=%s kind=%s mode=%s\n", p.Name, p.Kind, p.Mode)
		}
		return err
	})}
	check.Flags().StringVar(&chkName, "name", "", "期望的流水线名称（可选）")
	check.Flags().StringVarP(&chkFile, "file", "f", "", "本地 Starlark 流水线文件路径（默认为 stdin）")

	push := &cobra.Command{Use: "push [file.star ... | name [file]]", Short: "推送并热加载一个或多个流水线脚本", Args: cobra.ArbitraryArgs, RunE: f.run(func(c *cobra.Command, args []string, cl *ops.Client) error {
		targets, err := resolvePushTargets(pushName, pushFile, args)
		if err != nil {
			return err
		}
		if len(targets) == 1 {
			t := targets[0]
			content, _, err := readPipelineSource(c, t.filePath)
			if err != nil {
				return err
			}
			p, err := cl.PushPipeline(c.Context(), t.name, content)
			if err == nil {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "已推送流水线：name=%s kind=%s mode=%s file=%s\n", p.Name, p.Kind, p.Mode, p.FileName)
			}
			return err
		}
		succeeded := make([]string, 0, len(targets))
		for i, t := range targets {
			content, _, err := readPipelineSource(c, t.filePath)
			if err == nil {
				var p ops.Pipeline
				p, err = cl.PushPipeline(c.Context(), t.name, content)
				if err == nil {
					_, _ = fmt.Fprintf(c.OutOrStdout(), "已推送流水线：name=%s kind=%s mode=%s file=%s\n", p.Name, p.Kind, p.Mode, p.FileName)
					succeeded = append(succeeded, t.name)
					continue
				}
			}
			done := "已成功 0 个"
			if len(succeeded) > 0 {
				done = fmt.Sprintf("已成功 %d 个（%s）", len(succeeded), strings.Join(succeeded, ", "))
			}
			if rem := len(targets) - i - 1; rem > 0 {
				return fmt.Errorf("批量推送中断：%s；失败：%s（%s）：%w；剩余 %d 个未推送", done, t.name, t.filePath, err, rem)
			}
			return fmt.Errorf("批量推送中断：%s；失败：%s（%s）：%w", done, t.name, t.filePath, err)
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "共推送 %d 条流水线\n", len(succeeded))
		return nil
	})}
	push.Flags().StringVar(&pushName, "name", "", "流水线名称")
	push.Flags().StringVarP(&pushFile, "file", "f", "", "本地 Starlark 流水线文件路径（默认为 stdin）")

	get := f.oneArg("get [name]", "获取远端流水线脚本内容", "name", "流水线名称", "流水线名称（请传入位置参数或 --name）", func(c *cobra.Command, cl *ops.Client, name string) error {
		p, err := cl.GetPipeline(c.Context(), name)
		if err != nil {
			return err
		}
		if outPath := strings.TrimSpace(getOut); outPath != "" {
			if err := os.WriteFile(outPath, []byte(p.Content), 0o644); err != nil {
				return fmt.Errorf("写入流水线文件失败：%w", err)
			}
			return nil
		}
		_, err = io.WriteString(c.OutOrStdout(), p.Content)
		return err
	})
	get.Flags().StringVarP(&getOut, "output", "o", "", "输出到指定本地文件")

	del := f.oneArg("delete [name]", "删除远端流水线并热卸载", "name", "流水线名称", "流水线名称（请传入位置参数或 --name）", func(c *cobra.Command, cl *ops.Client, name string) error {
		if err := cl.DeletePipeline(c.Context(), name); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已删除流水线：%s\n", name)
		return nil
	})
	cmd.AddCommand(list, check, push, get, del, newOpsPipelineTemplateCmd())
	return cmd
}

func newOpsPipelineTemplateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "template", Short: "离线查看与导出内置官方流水线模板", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	list := &cobra.Command{Use: "list", Short: "列出内置官方流水线模板", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		for _, tpl := range templates.List() {
			files, err := tpl.Files()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(c.OutOrStdout(), "name=%s files=%d secrets=%s description=%s\n", tpl.Name, len(files), strings.Join(tpl.RequiredSecrets, ","), tpl.Description)
		}
		return nil
	}}
	var force bool
	export := &cobra.Command{Use: "export <模板名> [目标目录]", Short: "导出内置模板的 .star 文件到本地目录（默认拒绝覆盖）", Args: cobra.RangeArgs(1, 2), RunE: func(c *cobra.Command, args []string) error {
		tpl, err := templates.Get(args[0])
		if err != nil {
			return err
		}
		destDir := "." + string(os.PathSeparator) + tpl.Name
		if len(args) == 2 {
			if destDir = strings.TrimSpace(args[1]); destDir == "" {
				return fmt.Errorf("目标目录不能为空")
			}
		}
		written, err := tpl.Export(destDir, force)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已导出模板 %s（共 %d 个 .star 文件）到 %s\n", tpl.Name, len(written), destDir)
		_, _ = fmt.Fprintf(c.OutOrStdout(), "下一步：hbots ops pipeline push %s\n", filepath.Join(destDir, "*.star"))
		if len(tpl.RequiredSecrets) > 0 {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "所需密钥：%s（请通过 hbots ops secret set <密钥名> 注入）\n", strings.Join(tpl.RequiredSecrets, ", "))
		}
		return nil
	}}
	export.Flags().BoolVar(&force, "force", false, "覆盖目标目录中的同名 .star 文件")
	cmd.AddCommand(list, export)
	return cmd
}

type pushTarget struct {
	name     string
	filePath string
}

func isStarFile(s string) bool {
	ext := filepath.Ext(s)
	return strings.EqualFold(ext, ".star") && strings.TrimSuffix(filepath.Base(s), ext) != ""
}

func resolvePushTargets(flagName, flagFile string, args []string) ([]pushTarget, error) {
	name, filePath := strings.TrimSpace(flagName), strings.TrimSpace(flagFile)
	switch len(args) {
	case 0:
		if name == "" {
			return nil, fmt.Errorf("缺少流水线名称：请传入位置参数、--name 或 .star 文件路径")
		}
		return []pushTarget{{name: name, filePath: filePath}}, nil
	case 1:
		a := strings.TrimSpace(args[0])
		if name == "" && filePath == "" && isStarFile(a) {
			return []pushTarget{{name: strings.TrimSuffix(filepath.Base(a), filepath.Ext(a)), filePath: a}}, nil
		}
		if name == "" {
			name = a
		} else if filePath == "" {
			filePath = a
		}
		return []pushTarget{{name: name, filePath: filePath}}, nil
	case 2:
		a0, a1 := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
		if !isStarFile(a0) {
			if name != "" || filePath != "" {
				return nil, fmt.Errorf("指定两个位置参数时不能同时指定 --name 或 --file")
			}
			return []pushTarget{{name: a0, filePath: a1}}, nil
		}
	}
	if name != "" || filePath != "" {
		return nil, fmt.Errorf("批量推送多个文件时不能同时指定 --name 或 --file")
	}
	targets := make([]pushTarget, 0, len(args))
	for _, raw := range args {
		a := strings.TrimSpace(raw)
		if !isStarFile(a) {
			return nil, fmt.Errorf("批量推送多个文件时所有参数必须为 .star 文件路径，且不能指定显式流水线名或 --name（无效参数：%s）", a)
		}
		targets = append(targets, pushTarget{name: strings.TrimSuffix(filepath.Base(a), filepath.Ext(a)), filePath: a})
	}
	return targets, nil
}

func cleanRoles(roles []string) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		if s := strings.TrimSpace(r); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func pickArg(args []string, flagVal, label string) (string, error) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, nil
	}
	if len(args) > 0 {
		if v := strings.TrimSpace(args[0]); v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("缺少%s", label)
}

func readPipelineSource(c *cobra.Command, filePath string) (string, string, error) {
	var raw []byte
	var err error
	fileName := ""
	if filePath != "" && filePath != "-" {
		raw, err = os.ReadFile(filePath)
		fileName = filepath.Base(filePath)
	} else {
		raw, err = io.ReadAll(c.InOrStdin())
	}
	if err != nil {
		return "", "", fmt.Errorf("读取流水线脚本失败：%w", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", "", fmt.Errorf("流水线脚本内容不能为空")
	}
	return string(raw), fileName, nil
}

func readSecretValue(cmd *cobra.Command, valueFile string) (string, error) {
	var raw []byte
	var err error
	switch {
	case strings.TrimSpace(valueFile) != "":
		raw, err = os.ReadFile(valueFile)
	default:
		raw, err = io.ReadAll(cmd.InOrStdin())
	}
	if err != nil {
		return "", fmt.Errorf("读取密钥失败")
	}
	value := strings.TrimRight(string(raw), "\r\n")
	if value == "" {
		return "", fmt.Errorf("密钥值不能为空：请通过 stdin 或 --value-file 提供")
	}
	return value, nil
}
