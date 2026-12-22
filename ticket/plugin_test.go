package ticket_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/ticket"
)

func TestNewPluginCreateListApprove(t *testing.T) {
	svc, err := ticket.Open(ticket.Config{DBPath: filepath.Join(t.TempDir(), "ticket.db")}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := ticket.NewPlugin(svc)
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
	if approved["status"] != ticket.StatusApproved {
		t.Fatalf("approve = %#v", approved)
	}
}

func TestNewPluginRejectsNilService(t *testing.T) {
	if err := ticket.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}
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
