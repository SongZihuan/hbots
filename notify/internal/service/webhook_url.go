package service

import (
	"fmt"
	"net/url"
	"strings"
)

const secretPlaceholder = "{secret}"

func webhookUsesSecretPlaceholder(raw string) bool { return strings.Contains(raw, secretPlaceholder) }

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

func resolveWebhookURL(hook WebhookConfig) (string, error) {
	if !webhookUsesSecretPlaceholder(hook.URL) {
		return hook.URL, nil
	}
	if hook.Secret == "" {
		return "", fmt.Errorf("url contains {secret} but no secret is configured")
	}
	return strings.ReplaceAll(hook.URL, secretPlaceholder, hook.Secret), nil
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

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
