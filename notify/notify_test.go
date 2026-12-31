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
	if _, err := reg.steps["notify.send"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"to": "user:alice", "kind": "pr.triage.approval_required", "payload": map[string]any{"ticket_id": "t-9"},
		"actions": []any{
			map[string]any{"label": "通过", "pipeline": "ticket.approve", "params": map[string]any{"id": "t-9"}},
			map[string]any{"label": "拒绝", "pipeline": "ticket.reject", "params": map[string]any{"id": "t-9"}},
		},
	}}, nil); err != nil {
		t.Fatalf("send actions: %v", err)
	}
	if _, err := reg.steps["notify.send"].Execute(ctx, contract.StepSpec{Config: map[string]any{
		"to": "user:alice", "kind": "bad", "actions": []any{map[string]any{"label": "通过"}},
	}}, nil); err == nil {
		t.Fatal("expected invalid actions to fail notify.send")
	}

	items, err := svc.List(ctx, notifysvc.ListQuery{UserID: "alice"})
	if err != nil || len(items) != 2 || items[0].Kind != "ping" || items[0].Actions != nil {
		t.Fatalf("service List = %#v, %v", items, err)
	}
	if len(items[1].Actions) != 2 || items[1].Actions[0].Pipeline != "ticket.approve" || items[1].Actions[1].Params["id"] != "t-9" {
		t.Fatalf("stored actions = %#v", items[1].Actions)
	}

	out, err := reg.steps["notify.pull"].Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:alice"}}, &contract.StepState{
		Vars: actorVars{id: "alice"},
	})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	msgs, _ := out["messages"].([]notifysvc.Item)
	if len(msgs) != 2 || msgs[0].Kind != "ping" || msgs[0].Actions != nil {
		t.Fatalf("pull messages = %#v", out["messages"])
	}
	if len(msgs[1].Actions) != 2 || msgs[1].Actions[0].Label != "通过" || msgs[1].Actions[1].Label != "拒绝" {
		t.Fatalf("pull actions = %#v", msgs[1].Actions)
	}
}

func TestPullDefaultMergesUserAndRoleInboxes(t *testing.T) {
	t.Parallel()

	svc, err := notify.NewService(notify.Config{DBPath: filepath.Join(t.TempDir(), "notify.db")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := notify.NewPlugin(svc).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	pull := reg.steps["notify.pull"]
	ctx := context.Background()

	deliveries := []struct {
		to, kind string
	}{
		{"user:alice", "alice-1"},
		{"role:ops", "ops-1"},
		{"user:bob", "bob-1"},
		{"role:admin", "admin-1"},
		{"role:billing", "billing-1"},
		{"user:alice", "alice-2"},
		{"user:charlie", "charlie-1"},
	}
	for _, d := range deliveries {
		if err := svc.Notify(ctx, d.to, d.kind, map[string]any{"k": d.kind}); err != nil {
			t.Fatalf("Notify(%s, %s): %v", d.to, d.kind, err)
		}
	}

	// Default pull (omitted, empty, whitespace) merges user:alice + role:ops + role:admin, sorted by seq and deduped.
	for _, spec := range []contract.StepSpec{
		{},
		{Config: map[string]any{"to": ""}},
		{Config: map[string]any{"to": "   "}},
	} {
		out, err := pull.Execute(ctx, spec, &contract.StepState{
			Vars: actorVars{id: "alice", roles: `["ops", "admin", "ops"]`},
		})
		if err != nil {
			t.Fatalf("default pull (%#v): %v", spec, err)
		}
		msgs, ok := out["messages"].([]notifysvc.Item)
		if !ok {
			t.Fatalf("messages type = %T", out["messages"])
		}
		gotKinds := make([]string, len(msgs))
		for i, m := range msgs {
			gotKinds[i] = m.Kind
			if i > 0 && m.Seq <= msgs[i-1].Seq {
				t.Fatalf("messages not strictly ordered by seq: %#v", msgs)
			}
		}
		wantKinds := []string{"alice-1", "ops-1", "admin-1", "alice-2"}
		if len(gotKinds) != len(wantKinds) {
			t.Fatalf("default pull kinds = %#v, want %#v", gotKinds, wantKinds)
		}
		for i := range wantKinds {
			if gotKinds[i] != wantKinds[i] {
				t.Fatalf("default pull kinds = %#v, want %#v", gotKinds, wantKinds)
			}
		}
	}

	// User without roles only receives their own personal inbox.
	out, err := pull.Execute(ctx, contract.StepSpec{}, &contract.StepState{
		Vars: actorVars{id: "charlie"},
	})
	if err != nil {
		t.Fatalf("charlie default pull: %v", err)
	}
	charlieMsgs, _ := out["messages"].([]notifysvc.Item)
	if len(charlieMsgs) != 1 || charlieMsgs[0].Kind != "charlie-1" {
		t.Fatalf("charlie messages = %#v", charlieMsgs)
	}

	// User whose ID equals a role name without holding that role must not receive shared role messages.
	out, err = pull.Execute(ctx, contract.StepSpec{}, &contract.StepState{
		Vars: actorVars{id: "ops"},
	})
	if err != nil {
		t.Fatalf("ops-named user default pull: %v", err)
	}
	if opsUserMsgs, _ := out["messages"].([]notifysvc.Item); len(opsUserMsgs) != 0 {
		t.Fatalf("ops-named user without ops role got %#v, want empty", opsUserMsgs)
	}

	// Explicit to preserves single-inbox query and authorization checks.
	out, err = pull.Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:alice"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops", "admin"]`},
	})
	if err != nil {
		t.Fatalf("explicit user pull: %v", err)
	}
	if msgs, _ := out["messages"].([]notifysvc.Item); len(msgs) != 2 || msgs[0].Kind != "alice-1" || msgs[1].Kind != "alice-2" {
		t.Fatalf("explicit user pull = %#v", msgs)
	}

	out, err = pull.Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "role:admin"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops", "admin"]`},
	})
	if err != nil {
		t.Fatalf("explicit role pull: %v", err)
	}
	if msgs, _ := out["messages"].([]notifysvc.Item); len(msgs) != 1 || msgs[0].Kind != "admin-1" {
		t.Fatalf("explicit role pull = %#v", msgs)
	}

	if _, err := pull.Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "user:bob"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops", "admin"]`},
	}); err == nil {
		t.Fatal("expected explicit pull of another user inbox to fail")
	}
	if _, err := pull.Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "role:billing"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops", "admin"]`},
	}); err == nil {
		t.Fatal("expected explicit pull of unauthorized role inbox to fail")
	}
}

func TestPullKeepsHistoricalSharedRoleInboxAfterResolver(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "notify.db")
	shared, err := notify.NewService(notify.Config{DBPath: dbPath})
	if err != nil {
		t.Fatalf("NewService shared: %v", err)
	}
	ctx := context.Background()
	if err := shared.Notify(ctx, "role:ops", "shared-ops", nil); err != nil {
		t.Fatalf("Notify shared: %v", err)
	}
	if err := shared.Close(); err != nil {
		t.Fatalf("Close shared: %v", err)
	}

	svc, err := notify.NewService(notify.Config{
		DBPath: dbPath,
		RoleResolver: func(_ context.Context, role string) ([]string, error) {
			if role == "ops" {
				return []string{"alice", "carol"}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService resolved: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Notify(ctx, "role:ops", "fanout-ops", nil); err != nil {
		t.Fatalf("Notify fanout: %v", err)
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := notify.NewPlugin(svc).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	pull := reg.steps["notify.pull"]
	out, err := pull.Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "role:ops"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops"]`},
	})
	if err != nil {
		t.Fatalf("explicit role pull: %v", err)
	}
	msgs, _ := out["messages"].([]notifysvc.Item)
	if len(msgs) != 2 || msgs[0].Kind != "shared-ops" || msgs[1].Kind != "fanout-ops" || msgs[1].UserID != "alice" {
		t.Fatalf("historical+fanout role pull = %#v", msgs)
	}
}

func TestPullDefaultWithRoleResolverDoesNotLeakOtherUsers(t *testing.T) {
	t.Parallel()

	svc, err := notify.NewService(notify.Config{
		DBPath: filepath.Join(t.TempDir(), "notify.db"),
		RoleResolver: func(_ context.Context, role string) ([]string, error) {
			switch role {
			case "ops":
				return []string{"alice", "carol"}, nil
			case "admin":
				return []string{"alice"}, nil
			case "billing":
				return []string{"carol"}, nil
			default:
				return nil, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := notify.NewPlugin(svc).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	pull := reg.steps["notify.pull"]
	ctx := context.Background()

	for _, d := range []struct{ to, kind string }{
		{"user:alice", "alice-direct"},
		{"role:ops", "ops-fanout"},
		{"role:admin", "admin-fanout"},
		{"role:billing", "billing-fanout"},
		{"user:carol", "carol-direct"},
	} {
		if err := svc.Notify(ctx, d.to, d.kind, nil); err != nil {
			t.Fatalf("Notify(%s, %s): %v", d.to, d.kind, err)
		}
	}

	out, err := pull.Execute(ctx, contract.StepSpec{}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops", "admin"]`},
	})
	if err != nil {
		t.Fatalf("alice default pull: %v", err)
	}
	msgs, _ := out["messages"].([]notifysvc.Item)
	wantKinds := []string{"alice-direct", "ops-fanout", "admin-fanout"}
	if len(msgs) != len(wantKinds) {
		t.Fatalf("alice messages = %#v, want %v", msgs, wantKinds)
	}
	for i, want := range wantKinds {
		if msgs[i].Kind != want || msgs[i].UserID != "alice" {
			t.Fatalf("alice message[%d] = %#v, want kind=%q user_id=alice", i, msgs[i], want)
		}
		if i > 0 && msgs[i].Seq <= msgs[i-1].Seq {
			t.Fatalf("messages not strictly ordered by seq: %#v", msgs)
		}
	}

	out, err = pull.Execute(ctx, contract.StepSpec{Config: map[string]any{"to": "role:ops"}}, &contract.StepState{
		Vars: actorVars{id: "alice", roles: `["ops", "admin"]`},
	})
	if err != nil {
		t.Fatalf("alice explicit role pull: %v", err)
	}
	roleMsgs, _ := out["messages"].([]notifysvc.Item)
	if len(roleMsgs) != 1 || roleMsgs[0].Kind != "ops-fanout" || roleMsgs[0].UserID != "alice" {
		t.Fatalf("explicit role pull leaked or missed fan-out: %#v", roleMsgs)
	}
}

type actorVars struct{ id, roles string }

func (v actorVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "actor_id" {
		return v.id, nil
	}
	if ns == "runner" && key == "actor_roles" && v.roles != "" {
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
