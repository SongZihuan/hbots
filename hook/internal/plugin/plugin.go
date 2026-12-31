// Package plugin adapts a Provider as a BotGate hook status plugin.
package plugin

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/contract"
)

// Provider reports configured inbound endpoints.
type Provider interface {
	Status() any
}

type plugin struct{ provider Provider }

// New adapts Provider as a contract.Plugin.
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

func (p *plugin) Name() string { return "hook" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("hook provider is required")
	}
	r.RegisterStep(step{provider: p.provider})
	return nil
}

type step struct{ provider Provider }

func (s step) Type() string { return "hook.status" }

func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

func (s step) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return map[string]any{"endpoints": s.provider.Status()}, nil
}
