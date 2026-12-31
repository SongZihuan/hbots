// Package plugin adapts a Provider as a BotGate notification and inbox plugin.
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Provider delivers notifications, runs background webhook dispatch, and reads inbox items.
type Provider interface {
	contract.Notifier
	Send(ctx context.Context, to, kind string, payload map[string]any, actions any) error
	Run(ctx context.Context) error
	List(ctx context.Context, userID, role string) (any, error)
	ListInboxes(ctx context.Context, userID string, roles []string) (any, error)
}

type plugin struct{ provider Provider }

// New adapts Provider as a contract.Plugin that delivers notifications and inbox reads.
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

func (p *plugin) Name() string { return "notify" }

// Notifier returns the underlying in-process notifier contract.
func (p *plugin) Notifier() contract.Notifier {
	if p.provider == nil {
		return nil
	}
	return p.provider
}

func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("notify provider is required")
	}
	r.RegisterStep(step{provider: p.provider, typ: "notify.send"})
	r.RegisterStep(step{provider: p.provider, typ: "notify.pull"})
	r.AddBackground("notify", contract.AdaptBackground(p.provider.Run))
	return nil
}

type step struct {
	provider Provider
	typ      string
}

func (s step) Type() string { return s.typ }
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: s.typ != "notify.send", Modes: contract.StepBoth}
}

func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	to := cfg(spec, state, "to")
	if s.typ == "notify.send" {
		kind := cfg(spec, state, "kind")
		if kind == "" {
			kind = "notice"
		}
		payload, _ := first(spec, state, "payload").(map[string]any)
		if err := s.provider.Send(ctx, to, kind, payload, first(spec, state, "actions")); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "to": to, "kind": kind}, nil
	}
	actor, roles := verifiedActor(ctx, state)
	if actor == "" {
		return nil, fmt.Errorf("authenticated actor is required")
	}
	if to == "" {
		items, err := s.provider.ListInboxes(ctx, actor, roles)
		if err != nil {
			return nil, err
		}
		return map[string]any{"messages": items}, nil
	}
	userID, role := actor, ""
	if r, ok := strings.CutPrefix(to, "role:"); ok {
		if !contains(roles, r) {
			return nil, fmt.Errorf("actor %q cannot pull role inbox %q", actor, r)
		}
		userID, role = actor, r
	} else if id := strings.TrimPrefix(to, "user:"); id != actor {
		return nil, fmt.Errorf("actor %q cannot pull inbox %q", actor, to)
	}
	items, err := s.provider.List(ctx, userID, role)
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": items}, nil
}

func verifiedActor(ctx context.Context, state *contract.StepState) (string, []string) {
	if state == nil {
		return "", nil
	}
	actor := ""
	if state.Vars != nil {
		actor, _ = state.Vars.Get(ctx, "runner", "actor_id")
	}
	if actor == "" && state.Run != nil {
		actor = state.Run.ActorID
	}
	var roles []string
	if state.Vars != nil {
		if raw, err := state.Vars.Get(ctx, "runner", "actor_roles"); err == nil {
			roles = decodeRoles(raw)
		}
	}
	return strings.TrimSpace(actor), roles
}

func decodeRoles(raw string) []string {
	var roles []string
	if json.Unmarshal([]byte(raw), &roles) != nil {
		return nil
	}
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		if _, ok := seen[role]; ok {
			continue
		}
		seen[role] = struct{}{}
		out = append(out, role)
	}
	return out
}

func contains(items []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func cfg(spec contract.StepSpec, state *contract.StepState, key string) string {
	v, _ := first(spec, state, key).(string)
	return strings.TrimSpace(v)
}

func first(spec contract.StepSpec, state *contract.StepState, key string) any {
	if spec.Config != nil {
		if v, ok := spec.Config[key]; ok && v != nil {
			return v
		}
	}
	if state != nil {
		return state.Inputs[key]
	}
	return nil
}
