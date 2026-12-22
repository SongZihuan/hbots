// Package http is the controlled outbound HTTPS subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package http

import (
	"fmt"
	"time"
)

// Config is the pure Go configuration for the http subsystem.
type Config struct {
	Timeout          time.Duration
	MaxResponseBytes int64
}

// Validate checks http configuration invariants.
func (c Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout must be >= 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes < 0 {
		return fmt.Errorf("max_response_bytes must be >= 0, got %d", c.MaxResponseBytes)
	}
	return nil
}
