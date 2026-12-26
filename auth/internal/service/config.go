// Package service implements the identity service for Human and Bot users
// without any contract, plugin, botgate, hbots, or sibling subsystem dependencies.
package service

import (
	"fmt"
	"strings"
	"time"
)

const (
	StatusActive  = "active"
	StatusFrozen  = "frozen"
	RoleAdmin     = "admin"
	storeFileMode = 0o600
)

type Config struct {
	DBPath  string
	SignKey []byte
	Now     func() time.Time
}

// Validate checks auth configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
