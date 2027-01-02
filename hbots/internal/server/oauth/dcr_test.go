package oauth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

func TestDCRRegisterHTTPAndErrorMapping(t *testing.T) {
	authSvc, _ := newTestAuthService(t)
	mux := http.NewServeMux()
	oauth.RegisterRegistrationRoute(mux, authSvc)

	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, oauth.RegistrationPath, nil))
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s = %d Allow=%q, want 405 POST", method, w.Code, w.Header().Get("Allow"))
		}
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, oauth.RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if w.Code != http.StatusCreated || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("default register = %d ct=%q cc=%q body=%s", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"), w.Body.String())
	}
	var c1 oauth.Client
	if err := json.Unmarshal(w.Body.Bytes(), &c1); err != nil {
		t.Fatalf("decode c1: %v", err)
	}
	if !strings.HasPrefix(c1.ClientID, "hbots_") || c1.TokenEndpointAuthMethod != "none" || !reflect.DeepEqual(c1.GrantTypes, []string{"authorization_code"}) {
		t.Fatalf("unexpected c1: %+v", c1)
	}

	oversized := `{"redirect_uris":["https://example.com/cb"],"client_name":"` + strings.Repeat("x", 64<<10) + `"}`
	tests := []struct {
		name      string
		body      string
		wantError string
	}{
		{"missing_redirect_uris", `{}`, "invalid_redirect_uri"},
		{"http_non_loopback", `{"redirect_uris":["http://example.com/cb"]}`, "invalid_redirect_uri"},
		{"auth_method_secret", `{"redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"client_secret_basic"}`, "invalid_client_metadata"},
		{"grant_bad_value", `{"redirect_uris":["https://example.com/cb"],"grant_types":["client_credentials"]}`, "invalid_client_metadata"},
		{"invalid_json", `{bad`, "invalid_client_metadata"},
		{"json_array", `[]`, "invalid_client_metadata"},
		{"body_too_large", oversized, "invalid_client_metadata"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, oauth.RegistrationPath, strings.NewReader(tc.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s, want 400", rec.Code, rec.Body.String())
			}
			var out map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if out["error"] != tc.wantError {
				t.Fatalf("error = %q body=%s, want %q", out["error"], rec.Body.String(), tc.wantError)
			}
		})
	}

	nilMux := http.NewServeMux()
	oauth.RegisterRegistrationRoute(nilMux, nil)
	rec := httptest.NewRecorder()
	nilMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, oauth.RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil authSvc status = %d, want 503", rec.Code)
	}
}
