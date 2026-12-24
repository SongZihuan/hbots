package secret_test

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/secret"
)

func TestNewServiceAndNewPluginShareStore(t *testing.T) {
	t.Parallel()

	if err := secret.NewPlugin(nil, "").Register(&captureRegistrar{}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := secret.NewService(secret.Config{
		DBPath:     filepath.Join(t.TempDir(), "secrets.db"),
		MasterKey:  bytes.Repeat([]byte{0x11}, 32),
		PrivateKey: priv.Bytes(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if err := svc.Set("gh_token", "plain-secret"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	sealed, err := secret.Seal(svc.PublicKey(), "sealed-secret")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := svc.SetSealed("sealed_token", sealed); err != nil {
		t.Fatalf("SetSealed: %v", err)
	}

	reg := &captureRegistrar{}
	p := secret.NewPlugin(svc, "vault")
	if p.Name() != "secret" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	got, err := reg.secrets.Get(context.Background(), "gh_token")
	if err != nil || got != "plain-secret" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	gotSealed, err := reg.secrets.Get(context.Background(), "sealed_token")
	if err != nil || gotSealed != "sealed-secret" {
		t.Fatalf("Get sealed_token = %q, %v", gotSealed, err)
	}
}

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
