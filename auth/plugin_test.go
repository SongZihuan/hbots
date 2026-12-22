package auth_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/contract"
)

func TestNewPluginVerifyAndMe(t *testing.T) {
	svc, err := auth.New(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := auth.NewPlugin(svc)
	if p.Name() != "auth" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	var actor string
	state := &contract.StepState{
		Secrets: tokenSecrets{token: plain},
		SetRunVar: func(key, value string) {
			if key == "actor_id" {
				actor = value
			}
		},
	}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, state)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if out["id"] != admin.ID || actor != admin.ID {
		t.Fatalf("verify out=%#v actor=%q", out, actor)
	}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, state)
	if err != nil || me["name"] != "root" {
		t.Fatalf("me = %#v, %v", me, err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"allowed": []any{"someone-else"},
	}}, state); err == nil {
		t.Fatal("expected allowed list to reject unmatched identity")
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"allowed": []any{"root"},
	}}, state); err != nil {
		t.Fatalf("allowed by name: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"allowed": "root",
	}}, state); err == nil {
		t.Fatal("expected malformed allowed to fail closed")
	}
}

func TestNewPluginRejectsNilService(t *testing.T) {
	if err := auth.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}
}

type tokenSecrets struct{ token string }

func (s tokenSecrets) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "token" {
		return s.token, nil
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
