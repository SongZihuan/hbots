// Package secret is the encrypted secret store and opaque handle provider.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package secret

import (
	"fmt"
	"strings"
)

// Config is the pure Go configuration for the secret subsystem.
type Config struct {
	StorePath string
}

// Validate checks secret configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.StorePath) == "" {
		return fmt.Errorf("store_path is required")
	}
	return nil
}
