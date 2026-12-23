package httpclient_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/httpclient"
)

func TestNewServiceAndNewPluginShareClient(t *testing.T) {
	t.Parallel()

	if _, err := httpclient.NewService(httpclient.Config{Timeout: -time.Second}, nil); err == nil {
		t.Fatal("expected negative timeout to fail NewService")
	}
	if err := httpclient.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	const token = "super-secret-token"
	var sawAuth atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)

	host := strings.TrimPrefix(srv.URL, "https://")
	svc, err := httpclient.NewService(httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"vault.api_token": {Hosts: []string{host}, PathPrefixes: []string{"/v1"}},
		},
	}, mapResolver{"vault.api_token": token})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.Transport = srv.Client().Transport

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := httpclient.NewPlugin(svc)
	if p.Name() != "httpclient" {
		t.Fatalf("Name = %q, want httpclient", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	out, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodGet,
		"url":    srv.URL + "/v1/resource",
		"secret_headers": map[string]any{
			"Authorization": contract.SecretRef{Namespace: "vault", Key: "api_token"}.ToMarker(),
		},
	}}, nil)
	if err != nil {
		t.Fatalf("http.request: %v", err)
	}
	if out["status"] != http.StatusOK {
		t.Fatalf("status = %#v", out["status"])
	}
	if got, _ := sawAuth.Load().(string); got != token {
		t.Fatalf("Authorization = %q, want %q", got, token)
	}
}

type mapResolver map[string]string

func (m mapResolver) Get(_ context.Context, namespace, key string) (string, error) {
	if namespace != "" {
		key = namespace + "." + key
	}
	return m[key], nil
}

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
}

func (r *captureRegistrar) Host() contract.Host                                              { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)                          { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)               {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider)            {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
