// Package ticket is the generic approval ticket state machine.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package ticket

import (
	"fmt"
	"strings"
)

// Config is the pure Go configuration for the ticket subsystem.
type Config struct {
	DBPath string
}

// Validate checks ticket configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
