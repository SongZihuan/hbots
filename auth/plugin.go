package auth

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

type plugin struct{ svc *Service }

// NewPlugin adapts Service as a contract.Plugin that verifies tokens and exposes identity.
func NewPlugin(svc *Service) contract.Plugin { return &plugin{svc: svc} }
func (p *plugin) Name() string               { return "auth" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.svc == nil {
		return fmt.Errorf("auth service is required")
	}
	r.RegisterStep(step{svc: p.svc, typ: "auth.verify"})
	r.RegisterStep(step{svc: p.svc, typ: "auth.me"})
	return nil
}

type step struct {
	svc *Service
	typ string
}

func (s step) Type() string { return s.typ }
func (step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	user, err := s.resolve(ctx, spec, state)
	if err != nil {
		return nil, err
	}
	if s.typ == "auth.me" {
		return map[string]any{"id": user.ID, "name": user.Name, "status": user.Status, "roles": user.Roles}, nil
	}
	if role, _ := spec.Config["role"].(string); strings.TrimSpace(role) != "" && !slices.Contains(user.Roles, strings.TrimSpace(role)) {
		return nil, fmt.Errorf("identity %q lacks role %q", user.ID, role)
	}
	if state != nil && state.SetRunVar != nil {
		state.SetRunVar("actor_id", user.ID)
		state.SetRunVar("actor_name", user.Name)
	}
	return map[string]any{"ok": true, "id": user.ID, "name": user.Name, "roles": user.Roles}, nil
}

func (s step) resolve(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (*User, error) {
	token := ""
	if spec.Config != nil {
		if raw := spec.Config["token"]; raw != nil {
			var secrets contract.ValueResolver
			if state != nil {
				secrets = state.Secrets
			}
			resolved, err := contract.ResolveSecrets(ctx, raw, secrets)
			if err != nil {
				return nil, err
			}
			token, _ = resolved.(string)
		}
	}
	if token == "" && state != nil && state.Secrets != nil {
		token, _ = state.Secrets.Get(ctx, "runner", "token")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("token is required")
	}
	return s.svc.VerifyToken(token)
}
