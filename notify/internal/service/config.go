// Package service implements the routed notification and inbox service without
// any contract, plugin, botgate, hbots, or sibling subsystem dependencies.
package service

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

type Config struct {
	DBPath                      string
	Webhooks                    []WebhookConfig
	HTTPClient                  *http.Client
	WebhookTimeout              time.Duration
	WebhookMaxRetries           int
	WebhookRetryInitialInterval time.Duration
	RoleResolver                RoleResolver
	WebhookKey                  []byte // optional 32-byte master key encrypting stored webhook secrets and headers
	OnWebhookError              func(WebhookFailure)
}

type WebhookConfig struct {
	URL              string
	Secret           string
	Headers          map[string]string
	Format           string
	TelegramChatID   string
	TelegramKeyboard [][]map[string]string
}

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
