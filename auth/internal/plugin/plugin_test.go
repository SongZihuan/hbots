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
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "requester", "issuer": "gateway",
	}}, state); err != nil {
		t.Fatalf("raw token must match gateway/requester: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "approver",
	}}, state); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("raw admin token must fail capacity=approver, err=%v", err)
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

func TestPluginSignedContextDoesNotFallbackToVerifyToken(t *testing.T) {
	t.Parallel()

	signedTok := plugin.SignedContextPrefix + "valid"
	tamperedTok := plugin.SignedContextPrefix + "tampered"

	// Even if VerifyToken would accept the exact hbsc1: string, plugin must never call it.
	p := &signedMockProvider{
		tokens: map[string]*plugin.Identity{
			tamperedTok: {ID: "u-wrong", Name: "wrong", Status: "active", Roles: []string{"admin"}},
		},
		signed: map[string]*plugin.Identity{
			signedTok: {ID: "u1", Name: "alice", Status: "active", Roles: []string{"admin"}},
		},
		wantPipeline: "demo.query",
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := plugin.New(p).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	vars := map[string]string{}
	// Query path: Run is nil, pipeline name comes from vars sys.pipeline.
	queryState := &contract.StepState{
		Inputs:    map[string]any{"x": 1},
		Vars:      sysPipelineVar{name: "demo.query"},
		Secrets:   tokenSecrets{token: signedTok},
		SetRunVar: func(k, v string) { vars[k] = v },
	}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin", "allowed": []any{"alice"}}}, queryState)
	if err != nil || out["id"] != "u1" || vars["actor_id"] != "u1" || vars["actor_name"] != "alice" {
		t.Fatalf("signed auth.verify(query) = %#v vars=%#v err=%v", out, vars, err)
	}
	// Command path: Run.PipelineName takes precedence.
	cmdState := &contract.StepState{
		Run:     &contract.RunMeta{PipelineName: "demo.query", Inputs: map[string]any{"x": 1}},
		Secrets: tokenSecrets{token: signedTok},
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, cmdState); err != nil {
		t.Fatalf("signed auth.me(cmd): %v", err)
	}
	// Missing pipeline name is rejected without calling VerifyToken.
	noPipeState := &contract.StepState{Secrets: tokenSecrets{token: signedTok}}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, noPipeState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("missing pipeline name err = %v, want unauthorized", err)
	}
	// Wrong pipeline name rejected.
	wrongPipeState := &contract.StepState{Vars: sysPipelineVar{name: "other.pipe"}, Secrets: tokenSecrets{token: signedTok}}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, wrongPipeState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("wrong pipeline name err = %v, want unauthorized", err)
	}
	// Ancestor match in the engine call chain is accepted; the same token without a chain is not.
	ancestorCtx := contract.ContextWithCallChain(context.Background(), []contract.CallFrame{{Pipeline: "demo.query", Inputs: map[string]any{"x": 1}}})
	if _, err := reg.steps["auth.me"].Execute(ancestorCtx, contract.StepSpec{}, wrongPipeState); err != nil {
		t.Fatalf("ancestor call chain auth.me: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "owner"}}, queryState); err == nil {
		t.Fatal("expected missing role to fail")
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"capacity": "approver",
	}}, queryState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("legacy verifier must reject declared capacity, err=%v", err)
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Vars: sysPipelineVar{name: "demo.query"}, Secrets: tokenSecrets{token: tamperedTok}}); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("tampered hbsc1 err = %v, want unauthorized", err)
	}
	if p.verifyTokenCalls != 0 {
		t.Fatalf("VerifyToken must never be called for hbsc1:, got %d calls", p.verifyTokenCalls)
	}

	// Provider without SignedContextVerifier also rejects hbsc1: without calling VerifyToken.
	plainMock := &countingMockProvider{tokens: map[string]*plugin.Identity{tamperedTok: {ID: "u-wrong", Status: "active"}}}
	plainReg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := plugin.New(plainMock).Register(plainReg); err != nil {
		t.Fatalf("Register plain: %v", err)
	}
	if _, err := plainReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Vars: sysPipelineVar{name: "demo.query"}, Secrets: tokenSecrets{token: tamperedTok}}); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("non-verifier hbsc1 err = %v, want unauthorized", err)
	}
	if plainMock.calls != 0 {
		t.Fatalf("VerifyToken must not be called when SignedContextVerifier missing, got %d", plainMock.calls)
	}
}

type signedMockProvider struct {
	tokens           map[string]*plugin.Identity
	signed           map[string]*plugin.Identity
	wantPipeline     string
	verifyTokenCalls int
}

func (m *signedMockProvider) VerifyToken(plain string) (*plugin.Identity, error) {
	m.verifyTokenCalls++
	if id, ok := m.tokens[plain]; ok {
		return id, nil
	}
	return nil, errString("unauthorized")
}

func (m *signedMockProvider) VerifySignedContext(token, pipelineName string, _ map[string]any) (*plugin.Identity, error) {
	if m.wantPipeline != "" && pipelineName != m.wantPipeline {
		return nil, errString("unauthorized")
	}
	if id, ok := m.signed[token]; ok {
		return id, nil
	}
	return nil, errString("unauthorized")
}

func TestPluginSignedContextExpectCapacityAndIssuer(t *testing.T) {
	t.Parallel()

	signedTok := plugin.SignedContextPrefix + "valid"
	p := &expectMockProvider{
		signed:       map[string]*plugin.Identity{signedTok: {ID: "u1", Name: "root", Status: "active", Roles: []string{"admin"}}},
		wantPipeline: "demo.query",
		issuer:       "gateway",
		capacity:     "requester",
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := plugin.New(p).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	state := &contract.StepState{
		Vars:    sysPipelineVar{name: "demo.query"},
		Secrets: tokenSecrets{token: signedTok},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, state); err != nil {
		t.Fatalf("default requester verify: %v", err)
	}
	if p.lastCapacity != "" || p.lastIssuer != "" {
		t.Fatalf("undeclared expect = issuer %q capacity %q, want empty defaults", p.lastIssuer, p.lastCapacity)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "requester", "issuer": "gateway",
	}}, state); err != nil {
		t.Fatalf("matching expect: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "approver",
	}}, state); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("admin role must not replace capacity check, err=%v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"capacity": 1,
	}}, state); err == nil {
		t.Fatal("expected non-string capacity to fail closed")
	}

	ancestorCtx := contract.ContextWithCallChain(context.Background(), []contract.CallFrame{{Pipeline: "demo.query"}})
	childState := &contract.StepState{Vars: sysPipelineVar{name: "child.pipe"}, Secrets: tokenSecrets{token: signedTok}}
	if _, err := reg.steps["auth.verify"].Execute(ancestorCtx, contract.StepSpec{}, childState); err != nil {
		t.Fatalf("call chain default verify: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(ancestorCtx, contract.StepSpec{Config: map[string]any{"capacity": "approver"}}, childState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("call chain must still enforce capacity, err=%v", err)
	}
}

type expectMockProvider struct {
	signed       map[string]*plugin.Identity
	wantPipeline string
	issuer       string
	capacity     string
	lastIssuer   string
	lastCapacity string
}

func (m *expectMockProvider) VerifyToken(string) (*plugin.Identity, error) {
	return nil, errString("unauthorized")
}

func (m *expectMockProvider) VerifySignedContext(token, pipelineName string, inputs map[string]any) (*plugin.Identity, error) {
	return m.VerifySignedContextExpect(token, pipelineName, inputs, "", "")
}

func (m *expectMockProvider) VerifySignedContextExpect(token, pipelineName string, _ map[string]any, issuer, capacity string) (*plugin.Identity, error) {
	m.lastIssuer, m.lastCapacity = issuer, capacity
	if m.wantPipeline != "" && pipelineName != m.wantPipeline {
		return nil, errString("unauthorized")
	}
	wantCapacity := capacity
	if wantCapacity == "" {
		wantCapacity = "requester"
	}
	if m.capacity != wantCapacity {
		return nil, errString("unauthorized")
	}
	if issuer != "" && m.issuer != issuer {
		return nil, errString("unauthorized")
	}
	if id, ok := m.signed[token]; ok {
		return id, nil
	}
	return nil, errString("unauthorized")
}

type sysPipelineVar struct{ name string }

func (s sysPipelineVar) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "sys" && key == "pipeline" {
		return s.name, nil
	}
	return "", errString("missing")
}

type countingMockProvider struct {
	tokens map[string]*plugin.Identity
	calls  int
}

func (m *countingMockProvider) VerifyToken(plain string) (*plugin.Identity, error) {
	m.calls++
	if id, ok := m.tokens[plain]; ok {
		return id, nil
	}
	return nil, errString("unauthorized")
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
