package ticket

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

type plugin struct{ svc *Service }

// NewPlugin adapts Service as a contract.Plugin that exposes the ticket state machine.
func NewPlugin(svc *Service) contract.Plugin { return &plugin{svc: svc} }
func (p *plugin) Name() string               { return "ticket" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.svc == nil {
		return fmt.Errorf("ticket service is required")
	}
	for _, typ := range []string{"ticket.create", "ticket.get", "ticket.list", "ticket.approve", "ticket.reject"} {
		r.RegisterStep(step{svc: p.svc, typ: typ})
	}
	return nil
}

type step struct {
	svc *Service
	typ string
}

func (s step) Type() string { return s.typ }
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: s.typ == "ticket.get" || s.typ == "ticket.list", Modes: contract.StepBoth}
}

func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	switch s.typ {
	case "ticket.create":
		snap, _ := first(spec, state, "snapshot").(map[string]any)
		item, err := s.svc.Create(cfg(spec, state, "approver_role"), cfg(spec, state, "summary"), snap)
		return ticketOut(item), err
	case "ticket.get":
		item, err := s.svc.Get(cfg(spec, state, "id"))
		return ticketOut(item), err
	case "ticket.list":
		items, err := s.svc.List(cfg(spec, state, "status"), cfg(spec, state, "approver_role"))
		out := make([]map[string]any, 0, len(items))
		for i := range items {
			out = append(out, ticketOut(&items[i]))
		}
		return map[string]any{"tickets": out}, err
	default:
		actor, roles := verifiedActor(ctx, state)
		if actor == "" {
			return nil, fmt.Errorf("authenticated actor is required")
		}
		id, note := cfg(spec, state, "id"), cfg(spec, state, "note")
		var item *Ticket
		var err error
		if s.typ == "ticket.approve" {
			item, err = s.svc.Approve(ctx, id, actor, roles, note)
		} else {
			item, err = s.svc.Reject(ctx, id, actor, roles, note)
		}
		return ticketOut(item), err
	}
}

func ticketOut(item *Ticket) map[string]any {
	if item == nil {
		return nil
	}
	return map[string]any{"id": item.ID, "status": item.Status, "approver_role": item.ApproverRole, "summary": item.Summary, "snapshot": item.Snapshot, "decided_by": item.DecidedBy}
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
