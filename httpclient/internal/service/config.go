package service

import (
	"fmt"
	"time"
)

const (
	defaultTimeout          = 30 * time.Second
	defaultMaxResponseBytes = 1 << 20
)

type Config struct {
	Timeout          time.Duration
	MaxResponseBytes int64
}

func (c Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout must be >= 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes < 0 {
		return fmt.Errorf("max_response_bytes must be >= 0, got %d", c.MaxResponseBytes)
	}
	return nil
}
