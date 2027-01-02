package service

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

// Config 配置通知与收件箱服务及出站 Webhook 参数。
type Config struct {
	DBPath                      string
	Webhooks                    []WebhookConfig
	HTTPClient                  *http.Client
	WebhookTimeout              time.Duration
	WebhookMaxRetries           int
	WebhookRetryInitialInterval time.Duration
	RoleResolver                RoleResolver
	WebhookKey                  []byte // 可选的 32 字节主密钥，用于加密持久化 Webhook 的签名密钥与请求头
	OnWebhookError              func(WebhookFailure)
}

// WebhookConfig 描述单个静态或已解密的出站 Webhook 投递目标。
type WebhookConfig struct {
	URL              string
	Secret           string
	Headers          map[string]string
	Format           string
	TelegramChatID   string
	TelegramKeyboard [][]map[string]any
}

// Validate 校验通知服务数据库路径、重试参数、加密密钥长度与静态 Webhook 配置。
func (c Config) Validate() error {
	path := strings.TrimSpace(c.DBPath)
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "file:") || strings.Contains(path, "?") {
		return fmt.Errorf("db_path must be a local file path")
	}
	if c.WebhookTimeout < 0 {
		return fmt.Errorf("webhook_timeout must be >= 0, got %s", c.WebhookTimeout)
	}
	if c.WebhookMaxRetries < 0 {
		return fmt.Errorf("webhook_max_retries must be >= 0, got %d", c.WebhookMaxRetries)
	}
	if c.WebhookRetryInitialInterval < 0 {
		return fmt.Errorf("webhook_retry_initial_interval must be >= 0, got %s", c.WebhookRetryInitialInterval)
	}
	if n := len(c.WebhookKey); n != 0 && n != 32 {
		return fmt.Errorf("webhook_key must be 32 bytes, got %d", n)
	}
	for i, hook := range c.Webhooks {
		if strings.TrimSpace(hook.URL) == "" {
			return fmt.Errorf("webhooks[%d].url is required", i)
		}
		if webhookUsesSecretPlaceholder(hook.URL) && hook.Secret == "" {
			return fmt.Errorf("webhooks[%d].url contains {secret} but no secret is configured", i)
		}
		if hook.Secret != "" && !webhookUsesSecretPlaceholder(hook.URL) {
			if _, err := standardwebhooks.NewWebhook(hook.Secret); err != nil {
				return fmt.Errorf("webhooks[%d].secret: %w", i, err)
			}
		}
	}
	return nil
}
