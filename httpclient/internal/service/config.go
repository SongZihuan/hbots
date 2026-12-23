package service

import (
	"fmt"
	"strings"
	"time"
)

const (
	defaultTimeout          = 30 * time.Second
	defaultMaxResponseBytes = 1 << 20
)

type SecretRule struct {
	Hosts        []string
	PathPrefixes []string
}

type Config struct {
	Timeout          time.Duration
	MaxResponseBytes int64
	Secrets          map[string]SecretRule
}

func (c Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout must be >= 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes < 0 {
		return fmt.Errorf("max_response_bytes must be >= 0, got %d", c.MaxResponseBytes)
	}
	for name, rule := range c.Secrets {
		if strings.TrimSpace(name) == "" || len(rule.Hosts) == 0 {
			return fmt.Errorf("secret rule %q requires a name and hosts", name)
		}
		for _, prefix := range rule.PathPrefixes {
			if _, err := cleanPath(prefix); err != nil || strings.TrimSpace(prefix) == "" {
				return fmt.Errorf("secret %q path prefix %q is invalid", name, prefix)
			}
		}
	}
	return nil
}
