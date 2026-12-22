package notify_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/notify"
)

func TestNewPluginSendPullAndNotifier(t *testing.T) {
	svc, err := notify.Open(notify.Config{DBPath: filepath.Join(t.TempDir(), "notify.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	p := notify.NewPlugin(svc)
	provider, ok := p.(contract.NotifierProvider)
	if !ok || provider.Notifier() == nil {
		t.Fatal("expected NotifierProvider")
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if p.Name() != "notify" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.bg == nil {
		t.Fatal("expected notify background loop")
	}

	ctx := context.Background()
	if _, err := reg.steps["notify.send"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"to": "user:alice", "kind": "ping", "payload": map[string]any{"n": 1},
	}}, nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{}, nil); err == nil {
		t.Fatal("expected pull without authenticated actor to fail")
	}
	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:bob"}}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	}); err == nil {
		t.Fatal("expected pull of another inbox to fail")
	}
	out, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:alice"}}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	msgs, _ := out["messages"].([]notify.Item)
	if len(msgs) != 1 || msgs[0].Kind != "ping" {
		t.Fatalf("pull messages = %#v", out["messages"])
	}
}

func TestNewPluginRejectsNilService(t *testing.T) {
	if err := notify.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}
}

type actorVars struct{ id string }

func (v actorVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "actor_id" {
		return v.id, nil
	}
	return "", errString("missing")
}

type errString string

func (e errString) Error() string { return string(e) }

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
	bg    func(context.Context, contract.Host) error
}

func (r *captureRegistrar) Host() contract.Host                                   { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)               { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)    {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider) {}
func (r *captureRegistrar) AddBackground(_ string, fn func(context.Context, contract.Host) error) {
	r.bg = fn
}
