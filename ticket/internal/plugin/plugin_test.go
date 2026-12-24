package plugin_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/ticket/internal/plugin"
)

func TestNewPluginCreateListApproveReject(t *testing.T) {
	t.Parallel()

	mock := &mockProvider{items: map[string]*plugin.Record{}}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := plugin.New(mock)
	if p.Name() != "ticket" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ctx := context.Background()
	created, err := reg.steps["ticket.create"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"approver_role": "ops", "summary": "ship", "snapshot": map[string]any{"env": "prod"},
	}}, nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id, _ := created["id"].(string)
	listed, err := reg.steps["ticket.list"].Execute(ctx, contract.StepSpec{Config: map[string]any{"status": "pending"}}, nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	tickets, _ := listed["tickets"].([]map[string]any)
	if id == "" || len(tickets) != 1 {
		t.Fatalf("created=%#v listed=%#v", created, listed)
	}

	if _, err := reg.steps["ticket.approve"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"id": id, "actor_id": "lead", "actor_roles": []any{"ops"}, "note": "spoof",
	}}, nil); err == nil {
		t.Fatal("expected approve without authenticated actor to fail")
	}
	approved, err := reg.steps["ticket.approve"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"id": id, "note": "ok",
	}}, &contract.StepState{
		Run:  &contract.RunMeta{ActorID: "lead"},
		Vars: actorVars{id: "lead", roles: `["ops"]`},
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved["status"] != "approved" || approved["decided_by"] != "lead" || approved["decision_note"] != "ok" {
		t.Fatalf("approve = %#v", approved)
	}
	rejected, err := reg.steps["ticket.reject"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"id": id, "note": "hold",
	}}, &contract.StepState{
		Vars: actorVars{id: "lead", roles: `["ops"]`},
	})
	if err != nil || rejected["status"] != "rejected" || rejected["decision_note"] != "hold" {
		t.Fatalf("reject = %#v, %v", rejected, err)
	}
	got, err := reg.steps["ticket.get"].Execute(ctx, contract.StepSpec{Config: map[string]any{"id": id}}, nil)
	if err != nil || got["decision_note"] != "hold" {
		t.Fatalf("get = %#v, %v", got, err)
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	if err := plugin.New(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

type mockProvider struct {
	items map[string]*plugin.Record
}

func (m *mockProvider) Create(approverRole, summary string, snapshot map[string]any) (*plugin.Record, error) {
	rec := &plugin.Record{ID: "t1", Status: "pending", ApproverRole: approverRole, Summary: summary, Snapshot: snapshot}
	m.items[rec.ID] = rec
	return rec, nil
}

func (m *mockProvider) Get(id string) (*plugin.Record, error) {
	rec, ok := m.items[id]
	if !ok {
		return nil, errString("not found")
	}
	return rec, nil
}

func (m *mockProvider) List(status, _ string) ([]plugin.Record, error) {
	var out []plugin.Record
	for _, rec := range m.items {
		if status == "" || rec.Status == status {
			out = append(out, *rec)
		}
	}
	return out, nil
}

func (m *mockProvider) Approve(_ context.Context, id, actorID string, _ []string, note string) (*plugin.Record, error) {
	rec := m.items[id]
	rec.Status, rec.DecidedBy, rec.DecisionNote = "approved", actorID, note
	return rec, nil
}

func (m *mockProvider) Reject(_ context.Context, id, actorID string, _ []string, note string) (*plugin.Record, error) {
	rec := m.items[id]
	rec.Status, rec.DecidedBy, rec.DecisionNote = "rejected", actorID, note
	return rec, nil
}

type actorVars struct{ id, roles string }

func (v actorVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns != "runner" {
		return "", errString("missing")
	}
	switch key {
	case "actor_id":
		return v.id, nil
	case "actor_roles":
		return v.roles, nil
	}
	return "", errString("missing")
}

type errString string

func (e errString) Error() string { return string(e) }

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
}

func (r *captureRegistrar) Host() contract.Host                                              { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)                          { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)               {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider)            {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
