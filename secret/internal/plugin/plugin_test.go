package plugin_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/secret/internal/plugin"
)

func TestNewPluginRegistersSecretProvider(t *testing.T) {
	t.Parallel()

	mock := mapProvider{"gh_token": "plain-secret"}
	reg := &captureRegistrar{}
	p := plugin.New(mock, "vault")
	if p.Name() != "secret" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.secretNS != "vault" || reg.secrets == nil {
		t.Fatalf("secret provider = %q %#v", reg.secretNS, reg.secrets)
	}
	got, err := reg.secrets.Get(context.Background(), "gh_token")
	if err != nil || got != "plain-secret" {
		t.Fatalf("Get = %q, %v", got, err)
	}

	defReg := &captureRegistrar{}
	if err := plugin.New(mock, "  ").Register(defReg); err != nil {
		t.Fatalf("default namespace Register: %v", err)
	}
	if defReg.secretNS != "secret" {
		t.Fatalf("default namespace = %q, want secret", defReg.secretNS)
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	if err := plugin.New(nil, "").Register(&captureRegistrar{}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

type mapProvider map[string]string

func (m mapProvider) Get(_ context.Context, key string) (string, error) {
	v, ok := m[key]
	if !ok {
		return "", errString("missing")
	}
	return v, nil
}

type errString string

func (e errString) Error() string { return string(e) }

type captureRegistrar struct {
	secretNS string
	secrets  contract.ValueProvider
}

func (r *captureRegistrar) Host() contract.Host                                { return nil }
func (r *captureRegistrar) RegisterStep(contract.StepExecutor)                 {}
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider) {}
func (r *captureRegistrar) RegisterSecretProvider(ns string, p contract.ValueProvider) {
	r.secretNS, r.secrets = ns, p
}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
