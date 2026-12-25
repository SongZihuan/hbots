package auth_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/contract"
)

func TestNewServiceAndNewPluginShareStore(t *testing.T) {
	t.Parallel()

	if err := auth.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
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

	state := &contract.StepState{Secrets: tokenSecrets{token: plain}}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, state)
	if err != nil || out["id"] != admin.ID {
		t.Fatalf("auth.verify = %#v, %v", out, err)
	}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, state)
	if err != nil || me["name"] != "root" {
		t.Fatalf("auth.me = %#v, %v", me, err)
	}
}

func TestNewPluginTokenFallback(t *testing.T) {
	t.Parallel()

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	staticToken, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	var calls int
	fb := func(plain string) (*auth.Identity, error) {
		calls++
		if plain == "oauth-good" {
			return &auth.Identity{ID: "u_oauth", Name: "alice", Status: "active", Roles: []string{"bot"}}, nil
		}
		return nil, errString("fallback denied")
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc, nil, fb).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Static token hits without calling fallback.
	out, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Secrets: tokenSecrets{token: staticToken}})
	if err != nil || out["id"] != admin.ID || calls != 0 {
		t.Fatalf("static auth.me = %#v, err=%v, calls=%d", out, err, calls)
	}

	// Service.VerifyToken must never invoke fallback.
	if _, err := svc.VerifyToken("oauth-good"); err == nil || calls != 0 {
		t.Fatalf("svc.VerifyToken should reject oauth token without fallback: err=%v calls=%d", err, calls)
	}

	// Fallback handles unknown bearer token for auth.me and auth.verify (including role checks).
	oauthState := &contract.StepState{Secrets: tokenSecrets{token: "oauth-good"}}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, oauthState)
	if err != nil || me["id"] != "u_oauth" || me["name"] != "alice" || me["status"] != "active" {
		t.Fatalf("oauth auth.me = %#v, err=%v", me, err)
	}
	verified, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "bot"}}, oauthState)
	if err != nil || verified["id"] != "u_oauth" {
		t.Fatalf("oauth auth.verify(bot) = %#v, err=%v", verified, err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, oauthState); err == nil {
		t.Fatal("oauth bot identity must fail admin role check")
	}

	// When both static lookup and fallback fail, original unauthorized error is returned.
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Secrets: tokenSecrets{token: "unknown"}}); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("unknown token err = %v, want unauthorized", err)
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
