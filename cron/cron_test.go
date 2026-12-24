package cron_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron"
	cronsvc "github.com/SongZihuan/hbots/cron/internal/service"
)

func TestNewServiceAndNewPluginShareScheduler(t *testing.T) {
	t.Parallel()

	if err := cron.NewPlugin(nil).Register(&captureRegistrar{}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	var ran sync.WaitGroup
	ran.Add(1)
	svc, err := cron.NewService(cron.Config{
		DBPath: filepath.Join(t.TempDir(), "cron.db"),
		Jobs:   []cron.JobSpec{{Name: "tick", Interval: time.Hour, Immediate: true}},
		Runner: func(context.Context, cron.JobSpec) error { ran.Done(); return nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := cron.NewPlugin(svc)
	if p.Name() != "cron" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- reg.bg(ctx, nil) }()
	wait := make(chan struct{})
	go func() { ran.Wait(); close(wait) }()
	select {
	case <-wait:
	case <-time.After(2 * time.Second):
		t.Fatal("cron background did not run immediate job")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("background: %v", err)
	}

	out, err := reg.steps["cron.status"].Execute(context.Background(), contract.StepSpec{Type: "cron.status"}, nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	jobs, _ := out["jobs"].([]cronsvc.JobStatus)
	if len(jobs) != 1 || jobs[0].Name != "tick" {
		t.Fatalf("status jobs = %#v", out["jobs"])
	}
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
