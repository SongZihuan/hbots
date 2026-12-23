// Package plugin adapts a Provider as a BotGate SecretProvider plugin.
package plugin

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Provider resolves secret values by key within a single namespace.
type Provider = contract.ValueProvider

type plugin struct {
	provider Provider
	ns       string
}

// New adapts Provider as a contract.Plugin that registers a SecretProvider.
func New(p Provider, namespace string) contract.Plugin {
	if namespace = strings.TrimSpace(namespace); namespace == "" {
		namespace = "secret"
	}
	return &plugin{provider: p, ns: namespace}
}

func (p *plugin) Name() string { return "secret" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("secret provider is required")
	}
	r.RegisterSecretProvider(p.ns, p.provider)
	return nil
}
