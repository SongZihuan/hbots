package plugin_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron/internal/plugin"
)

func TestNewPluginRegistersBackgroundAndStatus(t *testing.T) {
	t.Parallel()

	ran := false
	mock := &mockProvider{
		run:    func(context.Context) error { ran = true; return nil },
		status: []map[string]any{{"name": "tick"}},
	}

	reg := &captureRegistrar{}
	p := plugin.New(mock)
	if p.Name() != "cron" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.bg == nil || reg.step == nil || reg.step.Type() != "cron.status" {
		t.Fatalf("registered bg=%v step=%v", reg.bg != nil, reg.step)
	}
	if err := reg.bg(context.Background(), nil); err != nil || !ran {
		t.Fatalf("background ran=%v err=%v", ran, err)
	}
	out, err := reg.step.Execute(context.Background(), contract.StepSpec{Type: "cron.status"}, nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	jobs, _ := out["jobs"].([]map[string]any)
	if len(jobs) != 1 || jobs[0]["name"] != "tick" {
		t.Fatalf("status jobs = %#v", out["jobs"])
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	if err := plugin.New(nil).Register(&captureRegistrar{}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

type mockProvider struct {
	run    func(context.Context) error
	status any
}

func (m *mockProvider) Run(ctx context.Context) error { return m.run(ctx) }
func (m *mockProvider) Status() any                   { return m.status }

type captureRegistrar struct {
	step contract.StepExecutor
	bg   func(context.Context, contract.Host) error
}

func (r *captureRegistrar) Host() contract.Host                                   { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)               { r.step = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)    {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider) {}
func (r *captureRegistrar) AddBackground(_ string, fn func(context.Context, contract.Host) error) {
	r.bg = fn
}
