package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

type plugin struct{ svc *Service }

// NewPlugin adapts Service as a contract.Plugin that delivers notifications and inbox reads.
func NewPlugin(svc *Service) contract.Plugin { return &plugin{svc: svc} }

func (p *plugin) Name() string                { return "notify" }
func (p *plugin) Notifier() contract.Notifier { return p.svc }

func (p *plugin) Register(r contract.Registrar) error {
	if p.svc == nil {
		return fmt.Errorf("notify service is required")
	}
	r.RegisterStep(step{svc: p.svc, typ: "notify.send"})
	r.RegisterStep(step{svc: p.svc, typ: "notify.pull"})
	r.AddBackground("notify", contract.AdaptBackground(p.svc.Run))
	return nil
}

type step struct {
	svc *Service
	typ string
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
		if err := s.svc.Notify(ctx, to, kind, payload); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "to": to, "kind": kind}, nil
	}
	actor, roles := verifiedActor(ctx, state)
	if actor == "" {
		return nil, fmt.Errorf("authenticated actor is required")
	}
	q := ListQuery{UserID: actor}
	if to != "" {
		if role, ok := strings.CutPrefix(to, "role:"); ok {
			if !contains(roles, role) {
				return nil, fmt.Errorf("actor %q cannot pull role inbox %q", actor, role)
			}
			q = ListQuery{Role: role}
		} else if id := strings.TrimPrefix(to, "user:"); id != actor {
			return nil, fmt.Errorf("actor %q cannot pull inbox %q", actor, to)
		}
	}
	items, err := s.svc.List(ctx, q)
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
	return roles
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
