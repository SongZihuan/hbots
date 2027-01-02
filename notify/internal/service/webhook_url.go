package service

import (
	"fmt"
	"net/url"
	"strings"
)

// secretPlaceholder 表示 Webhook URL 中用于嵌入签名密钥的占位符。
const secretPlaceholder = "{secret}"

// webhookUsesSecretPlaceholder 报告 URL 是否包含 {secret} 占位符。
func webhookUsesSecretPlaceholder(raw string) bool { return strings.Contains(raw, secretPlaceholder) }

// storeWebhookURL 校验并规范化待存储的 HTTP/HTTPS Webhook URL（保留占位符）。
func storeWebhookURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(strings.ReplaceAll(raw, secretPlaceholder, "secret"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("url must be a valid http:// or https:// URL with a host")
	}
	if webhookUsesSecretPlaceholder(raw) {
		return raw, nil
	}
	return u.String(), nil
}

// resolveWebhookURL 在发起投递时将 URL 中的 {secret} 占位符替换为实际密钥。
func resolveWebhookURL(hook WebhookConfig) (string, error) {
	if !webhookUsesSecretPlaceholder(hook.URL) {
		return hook.URL, nil
	}
	if hook.Secret == "" {
		return "", fmt.Errorf("url contains {secret} but no secret is configured")
	}
	return strings.ReplaceAll(hook.URL, secretPlaceholder, hook.Secret), nil
}

// redactedError 包装已脱敏的 Webhook 错误文案并保留原始错误链。
type redactedError struct {
	msg string
	err error
}

// Error 返回脱敏后的错误文本。
func (e *redactedError) Error() string { return e.msg }

// Unwrap 返回被包装的原始错误。
func (e *redactedError) Unwrap() error { return e.err }

// redactWebhookError 将错误文本中泄漏的完整 URL 与密钥明文替换为占位符。
func redactWebhookError(err error, hook WebhookConfig) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if resolved, resErr := resolveWebhookURL(hook); resErr == nil && resolved != hook.URL {
		msg = strings.ReplaceAll(msg, resolved, hook.URL)
		if u, err := url.Parse(resolved); err == nil {
			msg = strings.ReplaceAll(msg, u.String(), hook.URL)
			msg = strings.ReplaceAll(msg, u.Redacted(), hook.URL)
		}
	}
	if hook.Secret != "" {
		for _, v := range []string{hook.Secret, url.PathEscape(hook.Secret), url.QueryEscape(hook.Secret), url.PathEscape(url.PathEscape(hook.Secret))} {
			if v != "" {
				msg = strings.ReplaceAll(msg, v, secretPlaceholder)
			}
		}
	}
	if msg == err.Error() {
		return err
	}
	return &redactedError{msg: msg, err: err}
}
