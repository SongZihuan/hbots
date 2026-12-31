// Package service implements inbound webhook verification, persistence, and
// pipeline dispatch without contract, plugin, botgate, hbots, or sibling dependencies.
package service

import (
	"context"
	"fmt"
	"strings"
)

// Endpoint binds one callback name to a secret header, secret name, dedup path, and pipeline.
type Endpoint struct {
	Name         string `koanf:"name"`
	SecretHeader string `koanf:"secret_header"`
	SecretName   string `koanf:"secret_name"`
	DedupPath    string `koanf:"dedup_path"`
	Pipeline     string `koanf:"pipeline"`
}

// Runner executes one pipeline with the inbound payload. It must not attach a user identity.
type Runner func(ctx context.Context, pipeline string, inputs map[string]any) error

// SecretLookup reads a stored validation secret by name.
type SecretLookup interface {
	Get(ctx context.Context, key string) (string, error)
}

// Config configures the inbound webhook service.
type Config struct {
	DBPath       string       `koanf:"db_path"`
	MaxBodyBytes int64        `koanf:"max_body_bytes"`
	Endpoints    []Endpoint   `koanf:"endpoints"`
	Secrets      SecretLookup `koanf:"-"`
	Runner       Runner       `koanf:"-"`
}

// DefaultConfig returns storage defaults. Paths stay relative until the caller resolves them.
func DefaultConfig() Config {
	return Config{DBPath: "./data/inbound.db", MaxBodyBytes: 1 << 20}
}

// Validate checks hook configuration invariants.
func (c Config) Validate() error {
	if len(c.Endpoints) == 0 {
		return nil
	}
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	seen := map[string]struct{}{}
	for _, ep := range c.Endpoints {
		name := strings.TrimSpace(ep.Name)
		if name == "" || strings.TrimSpace(ep.SecretHeader) == "" || strings.TrimSpace(ep.SecretName) == "" || strings.TrimSpace(ep.DedupPath) == "" || strings.TrimSpace(ep.Pipeline) == "" {
			return fmt.Errorf("endpoint requires name, secret_header, secret_name, dedup_path, and pipeline")
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("duplicate endpoint %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}
