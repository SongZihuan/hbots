package plugin_test

import (
	"context"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron/internal/plugin"
)

func TestNewPluginRegistersBackgroundAndSteps(t *testing.T) {
	t.Parallel()

	ran := false
	var regName string
	var unregName string
	var invoked string
	mock := &mockProvider{
		run:    func(context.Context) error { ran = true; return nil },
		status: []map[string]any{{"name": "tick"}},
		register: func(name, _ string, _ time.Duration, _ bool, _ map[string]any) error {
			regName = name
			return nil
		},
		unregister: func(name string) error {
			unregName = name
			return nil
		},
		invoke: func(_ context.Context, pipeline string, _ map[string]any) error {
			invoked = pipeline
			return nil
		},
		verify: func(tok string) bool { return tok == "good-token" },
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := plugin.New(mock)
	if p.Name() != "cron" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.bg == nil || reg.steps["cron.status"] == nil || reg.steps["cron.verify"] == nil || reg.steps["cron.register"] == nil || reg.steps["cron.unregister"] == nil || reg.steps["cron.run"] == nil {
		t.Fatalf("registered bg=%v steps=%#v", reg.bg != nil, reg.steps)
	}
	if err := reg.bg(context.Background(), nil); err != nil || !ran {
		t.Fatalf("background ran=%v err=%v", ran, err)
	}
	out, err := reg.steps["cron.status"].Execute(context.Background(), contract.StepSpec{Type: "cron.status"}, nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	jobs, _ := out["jobs"].([]map[string]any)
	if len(jobs) != 1 || jobs[0]["name"] != "tick" {
		t.Fatalf("status jobs = %#v", out["jobs"])
	}
	if _, err := reg.steps["cron.register"].Execute(context.Background(), contract.StepSpec{
		Type:   "cron.register",
		Config: map[string]any{"name": "pr-1", "interval": "5s", "immediate": true, "payload": map[string]any{"pipeline": "p"}},
	}, nil); err != nil || regName != "pr-1" {
		t.Fatalf("register: regName=%q err=%v", regName, err)
	}
	if _, err := reg.steps["cron.unregister"].Execute(context.Background(), contract.StepSpec{
		Type:   "cron.unregister",
		Config: map[string]any{"name": "pr-1"},
	}, nil); err != nil || unregName != "pr-1" {
		t.Fatalf("unregister: unregName=%q err=%v", unregName, err)
	}
	if _, err := reg.steps["cron.verify"].Execute(context.Background(), contract.StepSpec{
		Type:   "cron.verify",
		Config: map[string]any{"token": "good-token"},
	}, nil); err != nil {
		t.Fatalf("verify good token: %v", err)
	}
	if _, err := reg.steps["cron.verify"].Execute(context.Background(), contract.StepSpec{
		Type:   "cron.verify",
		Config: map[string]any{"token": "bad-token"},
	}, nil); err == nil {
		t.Fatal("expected verify bad token to fail")
	}
	if _, err := reg.steps["cron.run"].Execute(context.Background(), contract.StepSpec{
		Type:   "cron.run",
		Config: map[string]any{"pipeline": "github.pr.approval_merge", "inputs": map[string]any{"pr_number": 1}},
	}, nil); err != nil || invoked != "github.pr.approval_merge" {
		t.Fatalf("run: invoked=%q err=%v", invoked, err)
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	if err := plugin.New(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

type mockProvider struct {
	run        func(context.Context) error
	status     any
	register   func(name, schedule string, interval time.Duration, immediate bool, payload map[string]any) error
	unregister func(name string) error
	invoke     func(ctx context.Context, pipeline string, inputs map[string]any) error
	verify     func(token string) bool
}

func (m *mockProvider) Run(ctx context.Context) error { return m.run(ctx) }
func (m *mockProvider) Status() any                   { return m.status }
func (m *mockProvider) Register(name, schedule string, interval time.Duration, immediate bool, payload map[string]any) error {
	if m.register != nil {
		return m.register(name, schedule, interval, immediate, payload)
	}
	return nil
}
func (m *mockProvider) Unregister(name string) error {
	if m.unregister != nil {
		return m.unregister(name)
	}
	return nil
}
func (m *mockProvider) Invoke(ctx context.Context, pipeline string, inputs map[string]any) error {
	if m.invoke != nil {
		return m.invoke(ctx, pipeline, inputs)
	}
	return nil
}
func (m *mockProvider) VerifyTriggerToken(token string) bool {
	if m.verify != nil {
		return m.verify(token)
	}
	return false
}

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
