package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/auth"
)

func TestValidateRedirectURI(t *testing.T) {
	valid := []string{
		"https://example.com/callback",
		"HTTPS://Example.COM:8443/cb?state=1",
		"http://127.0.0.1/cb",
		"http://127.0.0.1:8080/cb",
		"http://localhost/cb",
		"HTTP://LOCALHOST:3000/callback",
		"http://[::1]/cb",
		"http://[::1]:9090/cb",
		"com.example.app://callback",
		"com.example.app:/callback",
		"COM.Example.App-1://oauth/cb",
		"io.example+app:/cb",
	}
	for _, uri := range valid {
		if err := ValidateRedirectURI(uri); err != nil {
			t.Errorf("ValidateRedirectURI(%q) unexpected error: %v", uri, err)
		}
	}
	if err := ValidateRedirectURIs(valid); err != nil {
		t.Fatalf("ValidateRedirectURIs(valid) unexpected error: %v", err)
	}

	invalid := []string{
		"",
		"   ",
		" https://example.com/cb",
		"https://example.com/cb#frag",
		"https://example.com/cb#",
		"http://127.0.0.1:8080/cb#",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"custom://callback",
		"com.example.app:",
		"com.example.app://",
		"com.example.app:opaque",
		"127.0.0.1://cb",
		"com..example://cb",
		"http://example.com/cb",
		"http://127.0.0.1.example.com/cb",
		"http://localhost.example.com/cb",
		"http://127.0.0.2/cb",
		"https://",
		"https://:8443/cb",
		"https://user:pass@example.com/cb",
		"http://user@127.0.0.1:8080/cb",
		"https://example.com/bad path",
		"https://example.com/\nbad",
	}
	for _, uri := range invalid {
		if err := ValidateRedirectURI(uri); err == nil {
			t.Errorf("ValidateRedirectURI(%q) expected error, got nil", uri)
		}
	}
	if err := ValidateRedirectURIs(nil); err == nil {
		t.Fatal("ValidateRedirectURIs(nil) expected error")
	}
	if err := ValidateRedirectURIs([]string{}); err == nil {
		t.Fatal("ValidateRedirectURIs(empty) expected error")
	}
}

func TestDCRRegisterPersistenceAndAuthCoexistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	authSvc, err := auth.NewService(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("s"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = authSvc.Close() }()

	store, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	RegisterRegistrationRoute(mux, store)

	// Default omitted fields.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if w.Code != http.StatusCreated || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("default register = %d ct=%q cc=%q body=%s", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"), w.Body.String())
	}
	var c1 Client
	if err := json.Unmarshal(w.Body.Bytes(), &c1); err != nil {
		t.Fatalf("decode c1: %v", err)
	}
	if c1.ClientID == "" || c1.TokenEndpointAuthMethod != "none" || c1.ClientIDIssuedAt <= 0 {
		t.Fatalf("unexpected c1: %+v", c1)
	}
	if !reflect.DeepEqual(c1.GrantTypes, []string{"authorization_code"}) || !reflect.DeepEqual(c1.ResponseTypes, []string{"code"}) {
		t.Fatalf("unexpected c1 defaults: %+v", c1)
	}

	// Explicit fields with deduplicated grant_types.
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{
		"client_name": "  Demo Client  ",
		"redirect_uris": ["http://127.0.0.1:4321/cb", "com.example.app:/cb"],
		"grant_types": ["authorization_code", "refresh_token", "authorization_code"],
		"response_types": ["code"],
		"token_endpoint_auth_method": "none"
	}`)))
	if w2.Code != http.StatusCreated {
		t.Fatalf("explicit register = %d body=%s", w2.Code, w2.Body.String())
	}
	var c2 Client
	if err := json.Unmarshal(w2.Body.Bytes(), &c2); err != nil {
		t.Fatal(err)
	}
	if c2.ClientName != "Demo Client" || !reflect.DeepEqual(c2.GrantTypes, []string{"authorization_code", "refresh_token"}) {
		t.Fatalf("unexpected c2: %+v", c2)
	}

	// Mutate auth.db via auth.Service (triggers saveState DELETE users/user_roles/tokens).
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := authSvc.IssueToken(admin.ID); err != nil {
		t.Fatal(err)
	}

	// Reopen client store and verify clients persisted across restarts and auth saveState.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	got1, err := reopened.GetClient(c1.ClientID)
	if err != nil || !reflect.DeepEqual(got1, c1) {
		t.Fatalf("GetClient(c1) = %+v, err=%v, want %+v", got1, err, c1)
	}
	got2, err := reopened.GetClient(c2.ClientID)
	if err != nil || !reflect.DeepEqual(got2, c2) {
		t.Fatalf("GetClient(c2) = %+v, err=%v, want %+v", got2, err, c2)
	}
	if _, err := reopened.GetClient("missing"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("GetClient(missing) err = %v, want ErrClientNotFound", err)
	}
}

func TestDCRValidationErrorsAndMethods(t *testing.T) {
	store, err := OpenClientStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	mux := http.NewServeMux()
	RegisterRegistrationRoute(mux, store)

	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, RegistrationPath, nil))
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s = %d Allow=%q, want 405 POST", method, w.Code, w.Header().Get("Allow"))
		}
	}

	longName := strings.Repeat("a", 257)
	oversized := `{"redirect_uris":["https://example.com/cb"],"client_name":"` + strings.Repeat("x", 64<<10) + `"}`
	tests := []struct {
		name      string
		body      string
		wantError string
	}{
		{"missing_redirect_uris", `{}`, "invalid_redirect_uri"},
		{"empty_redirect_uris", `{"redirect_uris":[]}`, "invalid_redirect_uri"},
		{"http_non_loopback", `{"redirect_uris":["http://example.com/cb"]}`, "invalid_redirect_uri"},
		{"fragment_redirect", `{"redirect_uris":["https://example.com/cb#"]}`, "invalid_redirect_uri"},
		{"auth_method_secret", `{"redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"client_secret_basic"}`, "invalid_client_metadata"},
		{"grant_bad_value", `{"redirect_uris":["https://example.com/cb"],"grant_types":["client_credentials"]}`, "invalid_client_metadata"},
		{"grant_missing_auth_code", `{"redirect_uris":["https://example.com/cb"],"grant_types":["refresh_token"]}`, "invalid_client_metadata"},
		{"grant_empty", `{"redirect_uris":["https://example.com/cb"],"grant_types":[]}`, "invalid_client_metadata"},
		{"response_bad_value", `{"redirect_uris":["https://example.com/cb"],"response_types":["token"]}`, "invalid_client_metadata"},
		{"response_multiple", `{"redirect_uris":["https://example.com/cb"],"response_types":["code","id_token"]}`, "invalid_client_metadata"},
		{"response_empty", `{"redirect_uris":["https://example.com/cb"],"response_types":[]}`, "invalid_client_metadata"},
		{"client_name_too_long", `{"redirect_uris":["https://example.com/cb"],"client_name":"` + longName + `"}`, "invalid_client_metadata"},
		{"invalid_json", `{bad`, "invalid_client_metadata"},
		{"json_null", `null`, "invalid_client_metadata"},
		{"json_array", `[]`, "invalid_client_metadata"},
		{"empty_body", ``, "invalid_client_metadata"},
		{"body_too_large", oversized, "invalid_client_metadata"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(tc.body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s, want 400", w.Code, w.Body.String())
			}
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if out["error"] != tc.wantError {
				t.Fatalf("error = %q body=%s, want %q", out["error"], w.Body.String(), tc.wantError)
			}
		})
	}
}

func TestDCRClientLimit(t *testing.T) {
	store, err := OpenClientStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	mux := http.NewServeMux()
	RegisterRegistrationRoute(mux, store)

	countRows := func() int {
		t.Helper()
		var n int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_clients`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO oauth_clients (client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	for i := range maxRegisteredClients - 1 {
		if _, err := stmt.Exec(fmt.Sprintf("seed_%d", i), "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 1); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Registering the 1024th client succeeds.
	w1 := httptest.NewRecorder()
	mux.ServeHTTP(w1, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if w1.Code != http.StatusCreated {
		t.Fatalf("1024th register = %d body=%s, want 201", w1.Code, w1.Body.String())
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count = %d, want %d", got, maxRegisteredClients)
	}

	// Registering the 1025th client is rejected without adding a row.
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if w2.Code != http.StatusTooManyRequests || w2.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("1025th register = %d cc=%q body=%s, want 429 no-store", w2.Code, w2.Header().Get("Cache-Control"), w2.Body.String())
	}
	var out map[string]string
	if err := json.Unmarshal(w2.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["error"] != "invalid_client_metadata" {
		t.Fatalf("error = %q body=%s, want invalid_client_metadata", out["error"], w2.Body.String())
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after rejected HTTP register = %d, want %d", got, maxRegisteredClients)
	}

	// Direct CreateClient at limit returns ErrClientLimitReached without adding a row.
	err = store.CreateClient(Client{
		ClientID:                "overflow",
		ClientName:              "overflow",
		RedirectURIs:            []string{"https://example.com/cb"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        2,
	})
	if !errors.Is(err, ErrClientLimitReached) {
		t.Fatalf("CreateClient at limit err = %v, want ErrClientLimitReached", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after rejected CreateClient = %d, want %d", got, maxRegisteredClients)
	}
}
