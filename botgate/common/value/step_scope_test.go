package value_test

import (
	"context"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

type mapResolver map[string]string

func (m mapResolver) Get(_ context.Context, ns, key string) (string, error) {
	if v, ok := m[ns+"/"+key]; ok {
		return v, nil
	}
	return "", errMissing
}

var errMissing = errString("missing")

type errString string

func (e errString) Error() string { return string(e) }

type plainExec struct{}

func (plainExec) Type() string { return "plain" }
func (plainExec) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return nil, nil
}

type boundExec struct{}

func (boundExec) Type() string { return "bound" }
func (boundExec) BoundNamespaces() []string {
	return []string{"env"}
}
func (boundExec) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return nil, nil
}

func TestScopeStepStateSysAndRunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	innerVars := value.NewRunScoped(mapResolver{"env/HOME": "/tmp"}, map[string]string{"actor_id": "bot-1"})
	state := &contract.StepState{Vars: innerVars, Secrets: innerVars}
	sys := value.SysValues("run-1", "demo", "run_check", "bot-1")
	scoped := value.ScopeStepState(state, plainExec{}, contract.StepSpec{Config: map[string]any{}}, sys)

	for _, key := range []string{"run_id", "pipeline", "stage", "actor_id"} {
		got, err := scoped.Vars.Get(ctx, value.SysNamespace, key)
		if err != nil {
			t.Fatalf("sys %s: %v", key, err)
		}
		if got != sys[key] {
			t.Fatalf("sys %s = %q, want %q", key, got, sys[key])
		}
	}
	if _, err := scoped.Vars.Get(ctx, value.RunNamespace, "missing"); err == nil || !strings.Contains(err.Error(), "runner") {
		t.Fatalf("missing runner key should fail without fallback, got %v", err)
	}
	if _, err := scoped.Vars.Get(ctx, "env", "HOME"); err == nil || !strings.Contains(err.Error(), "not bound") {
		t.Fatalf("unbound vars namespace should be rejected, got %v", err)
	}
}

func TestScopeStepStateBoundNamespaceAndSecretHandles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	secrets := mapResolver{
		"runner/token":     "runner-secret",
		"env/GITHUB_TOKEN": "gh",
		"env/OTHER":        "nope",
		"vault/api":        "vault-secret",
	}
	state := &contract.StepState{
		Vars:    mapResolver{"env/HOME": "/tmp", "vault/x": "1"},
		Secrets: secrets,
	}

	bound := value.ScopeStepState(state, boundExec{}, contract.StepSpec{}, value.SysValues("", "p", "", ""))
	got, err := bound.Vars.Get(ctx, "env", "HOME")
	if err != nil || got != "/tmp" {
		t.Fatalf("bound vars env: got=%q err=%v", got, err)
	}
	if _, err := bound.Vars.Get(ctx, "vault", "x"); err == nil {
		t.Fatal("unbound vault vars should be rejected")
	}

	cfg := map[string]any{
		"token": contract.SecretRef{Namespace: "env", Key: "GITHUB_TOKEN"}.ToMarker(),
		"auth":  contract.SecretTemplate{Template: "Bearer {}", Refs: []contract.SecretRef{{Namespace: "vault", Key: "api"}}}.ToMarker(),
	}
	scoped := value.ScopeStepState(state, plainExec{}, contract.StepSpec{Config: cfg}, nil)
	resolved, err := contract.ResolveSecrets(ctx, cfg, scoped.Secrets)
	if err != nil {
		t.Fatalf("ResolveSecrets: %v", err)
	}
	m := resolved.(map[string]any)
	if m["token"] != "gh" || m["auth"] != "Bearer vault-secret" {
		t.Fatalf("resolved = %#v", m)
	}
	if _, err := scoped.Secrets.Get(ctx, "env", "OTHER"); err == nil || !strings.Contains(err.Error(), "not bound") {
		t.Fatalf("unpassed env secret should be rejected, got %v", err)
	}
	if _, err := scoped.Secrets.Get(ctx, "runner", "missing"); err == nil {
		t.Fatal("missing runner secret should fail")
	}
}
