package httpclient_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	httpclient "github.com/SongZihuan/hbots/httpclient"
)

func TestNewPluginExecutesRequestWithSecretHandle(t *testing.T) {
	t.Parallel()

	const token = "super-secret-token"
	var sawAuth atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)

	resolver := &mapResolver{values: map[string]string{"api_token": token}}
	svc := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}, PathPrefixes: []string{"/"}},
		},
	}, resolver)

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := httpclient.NewPlugin(svc)
	if p.Name() != "httpclient" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	out, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodGet,
		"url":    srv.URL + "/v1/resource",
		"secret_headers": map[string]any{
			"Authorization": contract.SecretRef{Key: "api_token"}.ToMarker(),
		},
	}}, nil)
	if err != nil {
		t.Fatalf("http.get: %v", err)
	}
	if out["status"] != http.StatusOK {
		t.Fatalf("status = %#v", out["status"])
	}
	if got, _ := sawAuth.Load().(string); got != token {
		t.Fatalf("Authorization = %q", got)
	}

	var sawBody atomic.Value
	bodySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sawBody.Store(string(raw))
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(bodySrv.Close)
	bodySvc := newTLSClient(t, bodySrv, httpclient.Config{}, nil)
	bodyReg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := httpclient.NewPlugin(bodySvc).Register(bodyReg); err != nil {
		t.Fatalf("Register body plugin: %v", err)
	}
	if _, err := bodyReg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodPost,
		"url":    bodySrv.URL + "/v1/resource",
		"body":   map[string]any{"n": 1},
	}}, nil); err != nil {
		t.Fatalf("structured body: %v", err)
	}
	if got, _ := sawBody.Load().(string); got != `{"n":1}` {
		t.Fatalf("posted body = %q", got)
	}
	if _, err := bodyReg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodPost,
		"url":    bodySrv.URL + "/v1/resource",
		"body":   map[string]any{"token": contract.SecretRef{Key: "api_token"}.ToMarker()},
	}}, nil); err == nil {
		t.Fatal("expected nested secret handle in body to be rejected")
	}
}

func TestNewPluginRejectsNilService(t *testing.T) {
	t.Parallel()
	if err := httpclient.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}
}

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
}

func (r *captureRegistrar) Host() contract.Host                                              { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)                          { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)               {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider)            {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
