package envbinding

import (
	"context"
	"fmt"
	"os"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Config holds configuration for the Env provider plugin.
type Config struct {
	Prefix string `koanf:"prefix" json:"prefix" yaml:"prefix"`
}

// DefaultConfig returns the default Env provider configuration.
func DefaultConfig() Config {
	return Config{}
}

// Validate checks Env provider configuration invariants.
func (c Config) Validate() error {
	return nil
}

// Binding registers the built-in `env` provider for both `.vars.env.*` (and `.vars.*`)
// and `.secrets.env.*` (and `.secrets.*`).
// Enterprises can mount additional providers (e.g. `op` for 1Password, `vault` for HashiCorp Vault)
// via RegisterVarProvider / RegisterSecretProvider without duplicating secrets.
type Binding struct {
	Prefix string
}

var _ plugin.Plugin = (*Binding)(nil)

func New(prefix string) *Binding {
	return NewWithConfig(Config{Prefix: prefix})
}

// NewWithConfig creates an Env provider Binding from Config.
func NewWithConfig(cfg Config) *Binding {
	return &Binding{Prefix: cfg.Prefix}
}

func (b *Binding) Name() string { return "env" }

func (b *Binding) Register(r plugin.Registrar) error {
	p := &envProvider{prefix: b.Prefix}
	r.RegisterVarProvider("env", p)
	r.RegisterSecretProvider("env", p)
	return nil
}

type envProvider struct {
	prefix string
}

func (p *envProvider) Get(_ context.Context, key string) (string, error) {
	val, ok := os.LookupEnv(p.prefix + key)
	if !ok {
		return "", fmt.Errorf("env key %q not found", p.prefix+key)
	}
	return val, nil
}
