package cron

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/contract"
)

type plugin struct{ svc *Service }

// NewPlugin adapts Service as a contract.Plugin that runs the scheduler in the background.
func NewPlugin(svc *Service) contract.Plugin { return &plugin{svc: svc} }

func (p *plugin) Name() string { return "cron" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.svc == nil {
		return fmt.Errorf("cron service is required")
	}
	r.AddBackground("cron", contract.AdaptBackground(p.svc.Run))
	r.RegisterStep(statusStep{svc: p.svc})
	return nil
}

type statusStep struct{ svc *Service }

func (statusStep) Type() string { return "cron.status" }
func (statusStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s statusStep) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return map[string]any{"jobs": s.svc.Status()}, nil
}
