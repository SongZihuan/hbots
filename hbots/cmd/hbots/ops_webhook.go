package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	opsapp "github.com/SongZihuan/hbots/hbots/internal/ops/app"
)

// webhookTestTimeout 定义单次出站 Webhook 测试投递的默认请求超时。
var webhookTestTimeout = 2 * time.Minute

// newOpsWebhookCmd 构造 `hbots ops notify webhook` 子命令树。
func newOpsWebhookCmd(f *opsFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "webhook", Short: "远程管理出站 Webhook（set/list/delete/test）", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
	printWebhook := func(w io.Writer, wh opsapi.Webhook) {
		_, _ = fmt.Fprintf(w, "id=%s target=%s url=%s enabled=%t has_secret=%t headers=%s format=%s telegram_chat_id=%s\n", wh.ID, wh.Target, wh.URL, wh.Enabled, wh.HasSecret, strings.Join(wh.HeaderNames, ","), wh.Format, wh.TelegramChatID)
	}
	var id, to, targetURL, secretFile, format, telegramChatID, telegramKeyboard string
	var secretStdin, clearSecret, disabled bool
	var rawHeaders []string
	set := &cobra.Command{
		Use:   "set",
		Short: "创建或更新出站 Webhook（密钥仅支持从 stdin 或文件读取）",
		Long: "创建或更新出站 Webhook。\n\n" +
			"--secret-stdin / --secret-file 在默认 JSON 格式下用于 Standard Webhooks 签名，密钥须为 whsec_... 或标准 base64。\n" +
			"URL 可包含 {secret} 占位符，发送前用已保存密钥替换；此时不再计算签名头，密钥可为任意非空值（例如 Bot Token）。\n" +
			"--format telegram 按 Telegram sendMessage 发送，需同时指定 --telegram-chat-id；可用 --telegram-keyboard 传入 inline keyboard JSON。\n" +
			"若接收端使用静态 Authorization: Bearer ... 或 X-Webhook-Secret 等认证头，请改用 --header K=V 传入。\n" +
			"服务端会加密保存请求头，list 与 set 仅显示请求头名称，不会回显头值。",
		Args: cobra.NoArgs,
		RunE: f.run(func(c *cobra.Command, _ []string, cl opsapp.Client) error {
			hasFile := strings.TrimSpace(secretFile) != ""
			if (secretStdin && hasFile) || (secretStdin && clearSecret) || (hasFile && clearSecret) {
				return fmt.Errorf("--secret-stdin、--secret-file 与 --clear-secret 不能同时使用")
			}
			trimmedID := strings.TrimSpace(id)
			if trimmedID == "" && (strings.TrimSpace(to) == "" || strings.TrimSpace(targetURL) == "") {
				return fmt.Errorf("创建 Webhook 必须指定 --to 和 --url")
			}
			req := opsapi.WebhookUpsertRequest{ID: trimmedID, Target: strings.TrimSpace(to), URL: strings.TrimSpace(targetURL), ClearSecret: clearSecret, Format: strings.TrimSpace(format), TelegramChatID: strings.TrimSpace(telegramChatID)}
			if kb := strings.TrimSpace(telegramKeyboard); kb != "" {
				req.TelegramKeyboard = []byte(kb)
			}
			if secretStdin || hasFile {
				var err error
				if req.Secret, err = readSecretValue(c, secretFile); err != nil {
					return err
				}
			}
			if len(rawHeaders) > 0 {
				req.Headers = make(map[string]string, len(rawHeaders))
				for _, item := range rawHeaders {
					k, v, ok := strings.Cut(item, "=")
					if k = strings.TrimSpace(k); !ok || k == "" {
						return fmt.Errorf("无效的请求头格式（应为 K=V）")
					}
					req.Headers[k] = v
				}
			}
			if c.Flags().Changed("disabled") {
				enabled := !disabled
				req.Enabled = &enabled
			}
			wh, err := cl.UpsertWebhook(c.Context(), req)
			if err == nil {
				printWebhook(c.OutOrStdout(), wh)
			}
			return err
		})}
	set.Flags().StringVar(&id, "id", "", "Webhook ID（指定时更新已有配置，省略时自动生成）")
	set.Flags().StringVar(&to, "to", "", "通知目标（user:<id>、role:<role> 或 *）")
	set.Flags().StringVar(&targetURL, "url", "", "Webhook 接收地址（http:// 或 https://）")
	set.Flags().BoolVar(&secretStdin, "secret-stdin", false, "从标准输入读取 Standard Webhooks 签名密钥（whsec_... 或标准 base64，去掉末尾换行）")
	set.Flags().StringVar(&secretFile, "secret-file", "", "从文件读取 Standard Webhooks 签名密钥（whsec_... 或标准 base64，去掉末尾换行）")
	set.Flags().BoolVar(&clearSecret, "clear-secret", false, "清除已保存的签名密钥")
	set.Flags().StringArrayVar(&rawHeaders, "header", nil, "自定义请求头 K=V（可重复；静态 Authorization: Bearer ... / X-Webhook-Secret 等认证头请用此参数传入；服务端加密保存且列表仅显示头名称；更新时未传则保留原请求头）")
	set.Flags().BoolVar(&disabled, "disabled", false, "禁用该 Webhook（创建默认启用；更新未传保留原状态；--disabled=false 可重新启用）")
	set.Flags().StringVar(&format, "format", "", "发送格式：省略或 json 为默认通知 JSON；telegram 为 Telegram sendMessage")
	set.Flags().StringVar(&telegramChatID, "telegram-chat-id", "", "Telegram chat_id（--format telegram 时必填；更新未传则保留）")
	set.Flags().StringVar(&telegramKeyboard, "telegram-keyboard", "", "Telegram inline keyboard JSON（二维按钮数组；传 [] 可清空；更新未传则保留）")

	list := &cobra.Command{Use: "list", Short: "列出所有出站 Webhook（脱敏）", Args: cobra.NoArgs, RunE: f.run(func(c *cobra.Command, _ []string, cl opsapp.Client) error {
		items, err := cl.ListWebhooks(c.Context())
		for _, wh := range items {
			printWebhook(c.OutOrStdout(), wh)
		}
		return err
	})}
	del := f.oneArg("delete [id]", "删除出站 Webhook", "id", "Webhook ID", "Webhook ID（请传入位置参数或 --id）", func(c *cobra.Command, cl opsapp.Client, whID string) error {
		if err := cl.DeleteWebhook(c.Context(), whID); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "已删除 Webhook：%s\n", whID)
		return nil
	})
	test := f.oneArg("test [id]", "触发单次 Webhook 测试投递", "id", "Webhook ID", "Webhook ID（请传入位置参数或 --id）", func(c *cobra.Command, cl opsapp.Client, whID string) error {
		if err := cl.TestWebhook(c.Context(), whID); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.OutOrStdout(), "Webhook %s 测试投递成功\n", whID)
		return nil
	})
	runTest := test.RunE
	test.RunE = func(c *cobra.Command, args []string) error {
		if !c.Flags().Changed("timeout") {
			prev := f.timeout
			f.timeout = webhookTestTimeout
			defer func() { f.timeout = prev }()
		}
		return runTest(c, args)
	}
	cmd.AddCommand(set, list, del, test)
	return cmd
}
