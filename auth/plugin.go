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
	if allowed := allowedOf(spec.Config["allowed"]); len(allowed) > 0 && !identityAllowed(user, allowed) {
		return nil, fmt.Errorf("identity %q is not in allowed list", user.ID)
	}
	if state != nil && state.SetRunVar != nil {
		state.SetRunVar("actor_id", user.ID)
		state.SetRunVar("actor_name", user.Name)
		state.SetRunVar("actor_roles", strings.Join(user.Roles, ","))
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

func allowedOf(v any) []string {
	switch items := v.(type) {
	case []string:
		return items
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func identityAllowed(user *User, allowed []string) bool {
	for _, item := range allowed {
		item = strings.TrimSpace(item)
		if item == "*" || item == user.ID {
			return true
		}
		if role, ok := strings.CutPrefix(item, "role:"); ok && slices.Contains(user.Roles, strings.TrimSpace(role)) {
			return true
		}
	}
	return false
}
