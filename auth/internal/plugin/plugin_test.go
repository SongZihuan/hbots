package plugin_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/auth/internal/plugin"
	"github.com/SongZihuan/hbots/contract"
)

func TestNewPluginVerifyAndMe(t *testing.T) {
	t.Parallel()

	mock := &mockProvider{
		tokens: map[string]*plugin.Identity{
			"tok-admin": {ID: "u1", Name: "root", Status: "active", Roles: []string{"admin"}},
		},
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := plugin.New(mock)
	if p.Name() != "auth" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	var actor string
	state := &contract.StepState{
		Secrets: tokenSecrets{token: "tok-admin"},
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
	if out["id"] != "u1" || actor != "u1" {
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
		"allowed": []any{"role:admin"},
	}}, state); err != nil {
		t.Fatalf("allowed by role: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"allowed": "root",
	}}, state); err == nil {
		t.Fatal("expected malformed allowed to fail closed")
	}
	// Resolve token via explicit SecretRef marker.
	out, err = reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"token": contract.SecretRef{Namespace: "runner", Key: "token"}.ToMarker(),
	}}, state)
	if err != nil || out["id"] != "u1" {
		t.Fatalf("verify via marker = %#v, %v", out, err)
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	if err := plugin.New(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

func TestNewPluginPrefersSignedContextOverToken(t *testing.T) {
	t.Parallel()

	mock := &mockSignedProvider{
		mockProvider: mockProvider{
			tokens: map[string]*plugin.Identity{
				"plain-tok": {ID: "u-plain", Name: "plain", Status: "active", Roles: []string{"bot"}},
			},
		},
		contexts: map[string]*plugin.Identity{
			"valid-sc": {ID: "u-sc", Name: "alice", Status: "active", Roles: []string{"admin"}},
		},
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := plugin.New(mock).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Default token marker transparently resolves signed_context instead of token.
	marker := contract.SecretRef{Namespace: "runner", Key: "token"}.ToMarker()
	vars := map[string]string{}
	state := &contract.StepState{
		Secrets: mapSecrets{
			plugin.SignedContextSecretKey: "valid-sc",
			"token":                       "plain-tok",
		},
		SetRunVar: func(k, v string) { vars[k] = v },
	}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"token":   marker,
		"role":    "admin",
		"allowed": []any{"role:admin"},
	}}, state)
	if err != nil || out["id"] != "u-sc" || vars["actor_id"] != "u-sc" || vars["actor_name"] != "alice" {
		t.Fatalf("verify signed_context out=%#v vars=%#v err=%v", out, vars, err)
	}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, state)
	if err != nil || me["id"] != "u-sc" || me["name"] != "alice" {
		t.Fatalf("me signed_context = %#v, %v", me, err)
	}

	// Invalid/expired signed_context must never fall back to a valid plaintext token.
	badState := &contract.StepState{
		Secrets: mapSecrets{
			plugin.SignedContextSecretKey: "tampered-sc",
			"token":                       "plain-tok",
		},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, badState); err == nil {
		t.Fatal("expected tampered signed_context to fail without falling back to token")
	}
	emptySCState := &contract.StepState{
		Secrets: mapSecrets{
			plugin.SignedContextSecretKey: "",
			"token":                       "plain-tok",
		},
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, emptySCState); err == nil {
		t.Fatal("expected empty signed_context to fail without falling back to token")
	}

	// Resumed async run with Run.ID and Run.ActorID calls VerifySignedContextForRun.
	runState := &contract.StepState{
		Run:     &contract.RunMeta{ID: "run-1", PipelineName: "p", ActorID: "u-sc"},
		Secrets: mapSecrets{plugin.SignedContextSecretKey: "expired-but-valid-sc"},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, runState); err != nil {
		t.Fatalf("resumed run verify: %v", err)
	}
	if mock.lastRunActor != "u-sc" {
		t.Fatalf("expected VerifySignedContextForRun with u-sc, got %q", mock.lastRunActor)
	}
}

type mockSignedProvider struct {
	mockProvider
	contexts     map[string]*plugin.Identity
	lastRunActor string
}

func (m *mockSignedProvider) VerifySignedContext(raw string) (*plugin.Identity, error) {
	if id, ok := m.contexts[raw]; ok {
		return id, nil
	}
	return nil, errString("invalid signed context")
}

func (m *mockSignedProvider) VerifySignedContextForRun(raw, expectedActorID string) (*plugin.Identity, error) {
	m.lastRunActor = expectedActorID
	if raw == "expired-but-valid-sc" && expectedActorID == "u-sc" {
		return &plugin.Identity{ID: "u-sc", Name: "alice", Status: "active", Roles: []string{"admin"}}, nil
	}
	return nil, errString("invalid signed context")
}

type mapSecrets map[string]string

func (m mapSecrets) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" {
		if v, ok := m[key]; ok {
			return v, nil
		}
	}
	return "", errString("missing")
}

type mockProvider struct {
	tokens map[string]*plugin.Identity
}

func (m *mockProvider) VerifyToken(plain string) (*plugin.Identity, error) {
	if id, ok := m.tokens[plain]; ok {
		return id, nil
	}
	return nil, errString("unauthorized")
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
