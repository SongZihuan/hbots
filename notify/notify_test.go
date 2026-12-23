package notify_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/notify"
	notifysvc "github.com/SongZihuan/hbots/notify/internal/service"
)

func TestNewServiceAndNewPluginShareInbox(t *testing.T) {
	t.Parallel()

	if err := notify.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	svc, err := notify.NewService(notify.Config{DBPath: filepath.Join(t.TempDir(), "notify.db")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	p := notify.NewPlugin(svc)
	np, ok := p.(contract.NotifierProvider)
	if !ok || np.Notifier() == nil {
		t.Fatal("expected NotifierProvider")
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ctx := context.Background()
	if _, err := reg.steps["notify.send"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"to": "user:alice", "kind": "ping", "payload": map[string]any{"n": 1},
	}}, nil); err != nil {
		t.Fatalf("send: %v", err)
	}

	items, err := svc.List(ctx, notifysvc.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 1 || items[0].Kind != "ping" {
		t.Fatalf("service List = %#v, %v", items, err)
	}

	out, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:alice"}}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	msgs, _ := out["messages"].([]notifysvc.Item)
	if len(msgs) != 1 || msgs[0].Kind != "ping" {
		t.Fatalf("pull messages = %#v", out["messages"])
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
}

func (r *captureRegistrar) Host() contract.Host                                              { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)                          { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)               {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider)            {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
