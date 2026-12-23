// Package plugin adapts a Provider as a BotGate cron background and status plugin.
package plugin

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/contract"
)

// Provider runs the scheduled loop and reports job status snapshots.
type Provider interface {
	Run(ctx context.Context) error
	Status() any
}

type plugin struct{ provider Provider }

// New adapts Provider as a contract.Plugin that runs the scheduler in the background.
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

func (p *plugin) Name() string { return "cron" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("cron provider is required")
	}
	r.AddBackground("cron", contract.AdaptBackground(p.provider.Run))
	r.RegisterStep(statusStep{provider: p.provider})
	return nil
}

type statusStep struct{ provider Provider }

func (statusStep) Type() string { return "cron.status" }
func (statusStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s statusStep) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return map[string]any{"jobs": s.provider.Status()}, nil
}
