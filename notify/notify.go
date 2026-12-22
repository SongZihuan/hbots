// Package notify is the notification and inbox subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package notify

import (
	"fmt"
	"strings"
)

// Config is the pure Go configuration for the notify subsystem.
type Config struct {
	DBPath string
}

// Validate checks notify configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
