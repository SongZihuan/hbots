package ticket_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/ticket"
	ticketsvc "github.com/SongZihuan/hbots/ticket/internal/service"
)

func TestNewServiceAndNewPluginShareStore(t *testing.T) {
	t.Parallel()

	if err := ticket.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	svc, err := ticket.NewService(ticket.Config{DBPath: filepath.Join(t.TempDir(), "ticket.db")}, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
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

	got, err := svc.Get(id)
	if err != nil || got.Status != ticketsvc.StatusPending {
		t.Fatalf("service Get = %#v, %v", got, err)
	}

	approved, err := reg.steps["ticket.approve"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"id": id, "note": "ok",
	}}, &contract.StepState{
		Vars: actorVars{id: "lead", roles: `["ops"]`},
	})
	if err != nil || approved["status"] != ticketsvc.StatusApproved || approved["decision_note"] != "ok" {
		t.Fatalf("approve = %#v, %v", approved, err)
	}
	gotPlugin, err := reg.steps["ticket.get"].Execute(ctx, contract.StepSpec{Config: map[string]any{"id": id}}, nil)
	if err != nil || gotPlugin["decision_note"] != "ok" {
		t.Fatalf("plugin get = %#v, %v", gotPlugin, err)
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
