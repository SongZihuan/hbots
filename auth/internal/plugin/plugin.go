// Package plugin adapts a Provider as a BotGate contract.Plugin for token verification.
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// SignedContextPrefix marks internal HMAC-signed identity contexts.
const SignedContextPrefix = "hbsc1:"

// Identity is the plugin-owned verified identity snapshot.
type Identity struct {
	ID     string
	Name   string
	Status string
	Roles  []string
}

// Provider verifies opaque bearer tokens into Identity values.
type Provider interface {
	VerifyToken(plain string) (*Identity, error)
}

// SignedContextVerifier verifies internal hbsc1: HMAC-signed contexts bound to pipeline and inputs.
type SignedContextVerifier interface {
	VerifySignedContext(token, pipelineName string, inputs map[string]any) (*Identity, error)
}

type plugin struct{ provider Provider }

// New adapts Provider as a contract.Plugin that verifies tokens and exposes identity.
func New(p Provider) contract.Plugin { return &plugin{provider: p} }
func (p *plugin) Name() string       { return "auth" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("auth provider is required")
	}
	r.RegisterStep(step{provider: p.provider, typ: "auth.verify"})
	r.RegisterStep(step{provider: p.provider, typ: "auth.me"})
	return nil
}

type step struct {
	provider Provider
	typ      string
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
	if spec.Config != nil {
		if role, _ := spec.Config["role"].(string); strings.TrimSpace(role) != "" && !slices.Contains(user.Roles, strings.TrimSpace(role)) {
			return nil, fmt.Errorf("identity %q lacks role %q", user.ID, role)
		}
	}
	if spec.Config != nil {
		if raw, present := spec.Config["allowed"]; present && raw != nil {
			allowed, err := allowedOf(raw)
			if err != nil {
				return nil, err
			}
			if !identityAllowed(user, allowed) {
				return nil, fmt.Errorf("identity %q is not in allowed list", user.ID)
			}
		}
	}
	if state != nil && state.SetRunVar != nil {
		roles, err := json.Marshal(user.Roles)
		if err != nil {
			return nil, err
		}
		state.SetRunVar("actor_id", user.ID)
		state.SetRunVar("actor_name", user.Name)
		state.SetRunVar("actor_roles", string(roles))
	}
	return map[string]any{"ok": true, "id": user.ID, "name": user.Name, "roles": user.Roles}, nil
}

func (s step) resolve(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (*Identity, error) {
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
	if strings.HasPrefix(strings.TrimSpace(token), SignedContextPrefix) {
		verifier, ok := s.provider.(SignedContextVerifier)
		pipeName, inputs := stepRequest(ctx, state)
		if !ok || pipeName == "" {
			return nil, fmt.Errorf("unauthorized")
		}
		if id, err := verifier.VerifySignedContext(token, pipeName, inputs); err == nil && id != nil {
			return id, nil
		}
		for _, frame := range contract.CallChainFromContext(ctx) {
			if id, err := verifier.VerifySignedContext(token, frame.Pipeline, frame.Inputs); err == nil && id != nil {
				return id, nil
			}
		}
		return nil, fmt.Errorf("unauthorized")
	}
	return s.provider.VerifyToken(token)
}

func stepRequest(ctx context.Context, state *contract.StepState) (string, map[string]any) {
	if state == nil {
		return "", nil
	}
	var name string
	inputs := state.Inputs
	if state.Run != nil {
		name = strings.TrimSpace(state.Run.PipelineName)
		if inputs == nil {
			inputs = state.Run.Inputs
		}
	}
	if name == "" && state.Vars != nil {
		name, _ = state.Vars.Get(ctx, "sys", "pipeline")
		name = strings.TrimSpace(name)
	}
	return name, inputs
}

func allowedOf(v any) ([]string, error) {
	var items []any
	switch raw := v.(type) {
	case []string:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if item = strings.TrimSpace(item); item == "" {
				return nil, fmt.Errorf("allowed entries must be non-empty strings")
			}
			out = append(out, item)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("allowed must be a non-empty list")
		}
		return out, nil
	case []any:
		items = raw
	default:
		return nil, fmt.Errorf("allowed must be a list of strings")
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("allowed must be a non-empty list")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("allowed entries must be non-empty strings")
		}
		out = append(out, strings.TrimSpace(s))
	}
	return out, nil
}

func identityAllowed(user *Identity, allowed []string) bool {
	for _, item := range allowed {
		if item == "*" || item == user.ID || item == user.Name {
			return true
		}
		if role, ok := strings.CutPrefix(item, "role:"); ok && slices.Contains(user.Roles, strings.TrimSpace(role)) {
			return true
		}
	}
	return false
}
