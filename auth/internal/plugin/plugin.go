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

// SignedContextSecretKey is the runner secret key carrying a gateway-issued signed context.
const SignedContextSecretKey = "signed_context"

// SignedContextPrefix marks serialized gateway-issued HMAC signed context tickets
// so execution plugins can distinguish them from opaque bearer tokens even when
// forwarded under runner secret key "token".
const SignedContextPrefix = "hbsc1:"

// IsSignedContext reports whether raw carries the gateway signed-context prefix.
func IsSignedContext(raw string) bool {
	return strings.HasPrefix(raw, SignedContextPrefix)
}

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

// SignedContextProvider is optionally implemented by Provider to verify gateway-issued
// HMAC signed contexts without requiring raw bearer tokens inside pipelines.
type SignedContextProvider interface {
	VerifySignedContext(raw string) (*Identity, error)
	VerifySignedContextForRun(raw, expectedActorID string) (*Identity, error)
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
	var secrets contract.ValueResolver
	if state != nil {
		secrets = state.Secrets
	}
	if spec.Config != nil {
		if raw := spec.Config[SignedContextSecretKey]; raw != nil {
			resolved, err := contract.ResolveSecrets(ctx, raw, secrets)
			if err != nil {
				return nil, err
			}
			sc, _ := resolved.(string)
			return s.verifySignedContext(ctx, sc, state)
		}
	}
	var rawToken any
	if spec.Config != nil {
		rawToken = spec.Config["token"]
	}
	if isDefaultTokenArg(rawToken) {
		if secrets != nil {
			if sc, err := secrets.Get(ctx, "runner", SignedContextSecretKey); err == nil {
				return s.verifySignedContext(ctx, sc, state)
			}
			if token, err := secrets.Get(ctx, "runner", "token"); err == nil && strings.TrimSpace(token) != "" {
				return s.verifyTokenOrSignedContext(ctx, token, state)
			}
		}
		return nil, fmt.Errorf("token is required")
	}
	resolved, err := contract.ResolveSecrets(ctx, rawToken, secrets)
	if err != nil {
		return nil, err
	}
	token, _ := resolved.(string)
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("token is required")
	}
	return s.verifyTokenOrSignedContext(ctx, token, state)
}

func (s step) verifyTokenOrSignedContext(ctx context.Context, raw string, state *contract.StepState) (*Identity, error) {
	if IsSignedContext(raw) {
		return s.verifySignedContext(ctx, raw, state)
	}
	return s.provider.VerifyToken(raw)
}

func (s step) verifySignedContext(ctx context.Context, raw string, state *contract.StepState) (*Identity, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("invalid signed context")
	}
	sp, ok := s.provider.(SignedContextProvider)
	if !ok {
		return nil, fmt.Errorf("signed context verification is not supported")
	}
	if actorID := admittedActorID(ctx, state); actorID != "" {
		return sp.VerifySignedContextForRun(raw, actorID)
	}
	return sp.VerifySignedContext(raw)
}

func admittedActorID(ctx context.Context, state *contract.StepState) string {
	if state == nil {
		return ""
	}
	if state.Run != nil && strings.TrimSpace(state.Run.ID) != "" && strings.TrimSpace(state.Run.ActorID) != "" {
		return strings.TrimSpace(state.Run.ActorID)
	}
	if state.Vars != nil {
		if actor, err := state.Vars.Get(ctx, "runner", "actor_id"); err == nil && strings.TrimSpace(actor) != "" {
			return strings.TrimSpace(actor)
		}
	}
	if strings.TrimSpace(state.ParentActorID) != "" {
		return strings.TrimSpace(state.ParentActorID)
	}
	return ""
}

func isDefaultTokenArg(raw any) bool {
	if raw == nil {
		return true
	}
	if ref, ok := raw.(contract.SecretRef); ok {
		return ref.Namespace == "runner" && ref.Key == "token"
	}
	m, ok := raw.(map[string]any)
	if !ok || len(m) != 1 {
		return false
	}
	inner, ok := m[contract.SecretMarkerKey].(map[string]any)
	if !ok {
		return false
	}
	ns, _ := inner["ns"].(string)
	key, _ := inner["key"].(string)
	return ns == "runner" && key == "token"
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
