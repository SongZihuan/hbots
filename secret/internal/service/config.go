// Package service implements the encrypted secret store and opaque handle
// provider without any contract, plugin, botgate, hbots, or sibling subsystem
// dependencies.
package service

import (
	"fmt"
	"strings"
)

const keySize, nonceSize, filePerm = 32, 12, 0o600

// Config is the pure Go configuration for the secret service.
// MasterKey and PrivateKey are required 32-byte values injected by the caller.
// This package does not read, write, or generate key sidecar files.
type Config struct {
	DBPath     string
	MasterKey  []byte
	PrivateKey []byte
}

// Validate checks secret configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if len(c.MasterKey) != keySize {
		return fmt.Errorf("master_key must be %d bytes", keySize)
	}
	if len(c.PrivateKey) != keySize {
		return fmt.Errorf("private_key must be %d bytes", keySize)
	}
	return nil
}
