// Package auth is the identity subsystem for Human and Bot users.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package auth

import (
	"fmt"
	"strings"
)

// Config is the pure Go configuration for the auth subsystem.
type Config struct {
	DBPath string
}

// Validate checks auth configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
