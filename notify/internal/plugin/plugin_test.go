package plugin_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/notify/internal/plugin"
)

func TestNewPluginSendPullAndNotifier(t *testing.T) {
	t.Parallel()

	mock := &mockProvider{}
	p := plugin.New(mock)
	np, ok := p.(contract.NotifierProvider)
	if !ok || np.Notifier() == nil {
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
	if len(mock.sent) != 1 || mock.sent[0].to != "user:alice" || mock.sent[0].kind != "ping" {
		t.Fatalf("sent = %#v", mock.sent)
	}
	if _, err := reg.steps["notify.send"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"to": "user:alice", "kind": "approve", "payload": map[string]any{"n": 2},
		"actions": []any{map[string]any{"label": "通过", "pipeline": "ticket.approve", "params": map[string]any{"id": "t-1"}}},
	}}, nil); err != nil {
		t.Fatalf("send actions: %v", err)
	}
	if len(mock.sent) != 2 || mock.sent[1].actions == nil {
		t.Fatalf("sent actions = %#v", mock.sent)
	}
	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{}, nil); err == nil {
		t.Fatal("expected pull without authenticated actor to fail")
	}
	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:bob"}}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	}); err == nil {
		t.Fatal("expected pull of another inbox to fail")
	}
	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "role:admin"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops"]`},
	}); err == nil {
		t.Fatal("expected pull of unauthorized role inbox to fail")
	}
	out, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:alice"}}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if mock.lastUser != "alice" || mock.lastRole != "" {
		t.Fatalf("list query = user:%q role:%q", mock.lastUser, mock.lastRole)
	}
	if out["messages"] == nil {
		t.Fatalf("pull messages = %#v", out["messages"])
	}
	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "role:ops"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops"]`},
	}); err != nil {
		t.Fatalf("pull role inbox: %v", err)
	}
	if mock.lastUser != "alice" || mock.lastRole != "ops" {
		t.Fatalf("role list query = user:%q role:%q", mock.lastUser, mock.lastRole)
	}

	for _, spec := range []contract.StepSpec{
		{},
		{Config: map[string]any{"to": ""}},
		{Config: map[string]any{"to": "   "}},
	} {
		out, err := reg.steps["notify.pull"].Execute(ctx, spec, &contract.StepState{
			Vars: actorVars{id: "alice", roles: `["ops", " admin ", "ops", ""]`},
		})
		if err != nil {
			t.Fatalf("default pull (%#v): %v", spec, err)
		}
		if out["messages"] == nil {
			t.Fatalf("default pull messages = %#v", out["messages"])
		}
		if mock.lastInboxesUser != "alice" || len(mock.lastInboxesRoles) != 2 || mock.lastInboxesRoles[0] != "ops" || mock.lastInboxesRoles[1] != "admin" {
			t.Fatalf("default list query = user:%q roles:%#v", mock.lastInboxesUser, mock.lastInboxesRoles)
		}
	}

	if _, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	}); err != nil {
		t.Fatalf("default pull without roles: %v", err)
	}
	if mock.lastInboxesUser != "alice" || len(mock.lastInboxesRoles) != 0 {
		t.Fatalf("default pull without roles = user:%q roles:%#v", mock.lastInboxesUser, mock.lastInboxesRoles)
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	p := plugin.New(nil)
	if np, ok := p.(contract.NotifierProvider); !ok || np.Notifier() != nil {
		t.Fatal("expected nil Notifier for nil provider")
	}
	if err := p.Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

type sentMsg struct {
	to, kind string
	payload  map[string]any
	actions  any
}

type mockProvider struct {
	sent             []sentMsg
	lastUser         string
	lastRole         string
	lastInboxesUser  string
	lastInboxesRoles []string
}

func (m *mockProvider) Notify(_ context.Context, to, kind string, payload map[string]any) error {
	return m.Send(context.Background(), to, kind, payload, nil)
}

func (m *mockProvider) Send(_ context.Context, to, kind string, payload map[string]any, actions any) error {
	m.sent = append(m.sent, sentMsg{to: to, kind: kind, payload: payload, actions: actions})
	return nil
}

func (m *mockProvider) Run(context.Context) error { return nil }

func (m *mockProvider) List(_ context.Context, userID, role string) (any, error) {
	m.lastUser, m.lastRole = userID, role
	return []map[string]any{{"kind": "ping"}}, nil
}

func (m *mockProvider) ListInboxes(_ context.Context, userID string, roles []string) (any, error) {
	m.lastInboxesUser = userID
	m.lastInboxesRoles = append([]string(nil), roles...)
	return []map[string]any{{"kind": "ping"}}, nil
}

type actorVars struct{ id, roles string }

func (v actorVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "actor_id" {
		return v.id, nil
	}
	if ns == "runner" && key == "actor_roles" {
		return v.roles, nil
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
