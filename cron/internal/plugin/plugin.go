// Package plugin adapts a Provider as a BotGate cron background and status plugin.
package plugin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/contract"
)

// Provider runs the scheduled loop, reports job status snapshots, and manages dynamic jobs.
type Provider interface {
	Run(ctx context.Context) error
	Status() any
	Register(name, schedule string, interval time.Duration, immediate bool, payload map[string]any) error
	Unregister(name string) error
	Invoke(ctx context.Context, pipeline string, inputs map[string]any) error
	VerifyTriggerToken(token string) bool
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
	for _, typ := range []string{"cron.status", "cron.verify", "cron.register", "cron.unregister", "cron.run"} {
		r.RegisterStep(step{provider: p.provider, typ: typ})
	}
	return nil
}

type step struct {
	provider Provider
	typ      string
}

func (s step) Type() string { return s.typ }
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: s.typ == "cron.status" || s.typ == "cron.verify", Modes: contract.StepBoth}
}

func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	switch s.typ {
	case "cron.status":
		return map[string]any{"jobs": s.provider.Status()}, nil
	case "cron.verify":
		token := ""
		if spec.Config != nil && spec.Config["token"] != nil {
			var secrets contract.ValueResolver
			if state != nil {
				secrets = state.Secrets
			}
			resolved, err := contract.ResolveSecrets(ctx, spec.Config["token"], secrets)
			if err != nil {
				return nil, err
			}
			token, _ = resolved.(string)
		}
		if token == "" && state != nil && state.Secrets != nil {
			token, _ = state.Secrets.Get(ctx, "runner", "cron_token")
		}
		if !s.provider.VerifyTriggerToken(token) {
			return nil, fmt.Errorf("invalid cron trigger token")
		}
		return map[string]any{"ok": true}, nil
	case "cron.register":
		name, _ := spec.Config["name"].(string)
		schedule, _ := spec.Config["schedule"].(string)
		immediate, _ := spec.Config["immediate"].(bool)
		payload, _ := spec.Config["payload"].(map[string]any)
		var interval time.Duration
		if raw, ok := spec.Config["interval"].(string); ok && strings.TrimSpace(raw) != "" {
			d, err := time.ParseDuration(strings.TrimSpace(raw))
			if err != nil {
				return nil, fmt.Errorf("invalid interval %q: %w", raw, err)
			}
			interval = d
		}
		if err := s.provider.Register(name, schedule, interval, immediate, payload); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "name": strings.TrimSpace(name)}, nil
	case "cron.unregister":
		name, _ := spec.Config["name"].(string)
		if err := s.provider.Unregister(name); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "name": strings.TrimSpace(name)}, nil
	case "cron.run":
		pipeline, _ := spec.Config["pipeline"].(string)
		inputs, _ := spec.Config["inputs"].(map[string]any)
		if err := s.provider.Invoke(ctx, pipeline, inputs); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "pipeline": strings.TrimSpace(pipeline)}, nil
	default:
		return nil, fmt.Errorf("unknown cron step %q", s.typ)
	}
}
