// Package plugin adapts a Provider as a BotGate approval ticket plugin.
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Record is the plugin-owned approval ticket projection.
type Record struct {
	ID           string
	Status       string
	ApproverRole string
	Summary      string
	DecidedBy    string
	DecisionNote string
	Snapshot     map[string]any
}

// Provider manages approval ticket lifecycle operations.
type Provider interface {
	Create(approverRole, summary string, snapshot map[string]any) (*Record, error)
	Get(id string) (*Record, error)
	List(status, approverRole string) ([]Record, error)
	Approve(ctx context.Context, id, actorID string, actorRoles []string, note string) (*Record, error)
	Reject(ctx context.Context, id, actorID string, actorRoles []string, note string) (*Record, error)
}

type plugin struct{ provider Provider }

// New adapts Provider as a contract.Plugin that exposes the ticket state machine.
func New(p Provider) contract.Plugin { return &plugin{provider: p} }
func (p *plugin) Name() string       { return "ticket" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("ticket provider is required")
	}
	for _, typ := range []string{"ticket.create", "ticket.get", "ticket.list", "ticket.approve", "ticket.reject"} {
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
	return contract.StepCapabilities{ReadOnly: s.typ == "ticket.get" || s.typ == "ticket.list", Modes: contract.StepBoth}
}

func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	switch s.typ {
	case "ticket.create":
		snap, _ := first(spec, state, "snapshot").(map[string]any)
		item, err := s.provider.Create(cfg(spec, state, "approver_role"), cfg(spec, state, "summary"), snap)
		return recordOut(item), err
	case "ticket.get":
		item, err := s.provider.Get(cfg(spec, state, "id"))
		return recordOut(item), err
	case "ticket.list":
		items, err := s.provider.List(cfg(spec, state, "status"), cfg(spec, state, "approver_role"))
		out := make([]map[string]any, 0, len(items))
		for i := range items {
			out = append(out, recordOut(&items[i]))
		}
		return map[string]any{"tickets": out}, err
	default:
		actor, roles := verifiedActor(ctx, state)
		if actor == "" {
			return nil, fmt.Errorf("authenticated actor is required")
		}
		id, note := cfg(spec, state, "id"), cfg(spec, state, "note")
		var item *Record
		var err error
		if s.typ == "ticket.approve" {
			item, err = s.provider.Approve(ctx, id, actor, roles, note)
		} else {
			item, err = s.provider.Reject(ctx, id, actor, roles, note)
		}
		return recordOut(item), err
	}
}

func recordOut(item *Record) map[string]any {
	if item == nil {
		return nil
	}
	return map[string]any{"id": item.ID, "status": item.Status, "approver_role": item.ApproverRole, "summary": item.Summary, "snapshot": item.Snapshot, "decided_by": item.DecidedBy, "decision_note": item.DecisionNote}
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
		actor = strings.TrimSpace(state.Run.ActorID)
	}
	roles := []string{}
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
