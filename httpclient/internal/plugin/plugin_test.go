package plugin_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/httpclient/internal/plugin"
)

func TestNewPluginDecodesRequestsAndValidatesHandles(t *testing.T) {
	t.Parallel()

	mock := &mockProvider{resp: &plugin.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := plugin.New(mock)
	if p.Name() != "httpclient" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Marker secret handle.
	out, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodGet,
		"url":    "https://api.example.com/v1/resource",
		"secret_headers": map[string]any{
			"Authorization": contract.SecretRef{Namespace: "vault", Key: "api_token"}.ToMarker(),
		},
	}}, nil)
	if err != nil {
		t.Fatalf("http.request marker: %v", err)
	}
	if out["status"] != http.StatusOK || out["body"] != `{"ok":true}` {
		t.Fatalf("out = %#v", out)
	}
	if got := mock.lastReq.SecretHeaders["Authorization"]; got.Template != "{}" || len(got.Refs) != 1 || got.Refs[0].Namespace != "vault" || got.Refs[0].Key != "api_token" {
		t.Fatalf("SecretHeaders[Authorization] = %#v", got)
	}

	// Direct contract.SecretTemplate.
	tpl := contract.SecretTemplate{Template: "Bearer {}", Refs: []contract.SecretRef{{Key: "api_token"}}}
	if _, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodGet,
		"url":    "https://api.example.com/v1/resource",
		"secret_headers": map[string]any{
			"Authorization": tpl,
		},
	}}, nil); err != nil {
		t.Fatalf("http.request template: %v", err)
	}
	if got := mock.lastReq.SecretHeaders["Authorization"]; got.Template != "Bearer {}" || len(got.Refs) != 1 || got.Refs[0].Key != "api_token" {
		t.Fatalf("SecretHeaders[Authorization] = %#v", got)
	}

	// Structured JSON body.
	if _, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodPost,
		"url":    "https://api.example.com/v1/resource",
		"body":   map[string]any{"n": 1},
	}}, nil); err != nil {
		t.Fatalf("structured body: %v", err)
	}
	if string(mock.lastReq.Body) != `{"n":1}` {
		t.Fatalf("posted body = %q", mock.lastReq.Body)
	}

	// Nested secret handle in structured body must be rejected.
	if _, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodPost,
		"url":    "https://api.example.com/v1/resource",
		"body":   map[string]any{"token": contract.SecretRef{Key: "api_token"}.ToMarker()},
	}}, nil); err == nil {
		t.Fatal("expected nested secret handle in body to be rejected")
	}

	// Plain string in secret_headers must be rejected.
	if _, err := reg.steps["http.request"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"method": http.MethodGet,
		"url":    "https://api.example.com/v1/resource",
		"secret_headers": map[string]any{
			"Authorization": "raw-token",
		},
	}}, nil); err == nil {
		t.Fatal("expected plain string in secret_headers to be rejected")
	}
}

func TestNewPluginRejectsNilProvider(t *testing.T) {
	t.Parallel()
	if err := plugin.New(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil provider to fail Register")
	}
}

type mockProvider struct {
	lastReq plugin.Request
	resp    *plugin.Response
	err     error
}

func (m *mockProvider) Do(_ context.Context, req plugin.Request) (*plugin.Response, error) {
	m.lastReq = req
	if m.err != nil {
		return nil, m.err
	}
	return m.resp, nil
}

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
}

func (r *captureRegistrar) Host() contract.Host                                              { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)                          { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)               {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider)            {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
