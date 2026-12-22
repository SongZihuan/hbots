// Package cron is the in-process scheduled polling subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package cron

import (
	"fmt"
	"strings"
	"time"
)

// Config is the pure Go configuration for the cron subsystem.
type Config struct {
	DBPath       string
	SyncInterval time.Duration
}

// Validate checks cron configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.SyncInterval < 0 {
		return fmt.Errorf("sync_interval must be >= 0, got %s", c.SyncInterval)
	}
	return nil
}
