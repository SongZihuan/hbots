package oauth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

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
	if _, err := stmt.Exec("seed_tie_b", "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 10); err != nil {
		_ = stmt.Close()
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := stmt.Exec("seed_tie_a", "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 10); err != nil {
		_ = stmt.Close()
		_ = tx.Rollback()
		t.Fatal(err)
	}
	for i := range maxRegisteredClients - 3 {
		if _, err := stmt.Exec(fmt.Sprintf("seed_%04d", i), "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 20+i); err != nil {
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

	// Registering the 1024th client succeeds without eviction.
	w1 := httptest.NewRecorder()
	mux.ServeHTTP(w1, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if w1.Code != http.StatusCreated || w1.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("1024th register = %d cc=%q body=%s, want 201 no-store", w1.Code, w1.Header().Get("Cache-Control"), w1.Body.String())
	}
	var c1024 Client
	if err := json.Unmarshal(w1.Body.Bytes(), &c1024); err != nil {
		t.Fatalf("decode c1024: %v", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count = %d, want %d", got, maxRegisteredClients)
	}
	for _, id := range []string{"seed_tie_a", "seed_tie_b", c1024.ClientID} {
		if _, err := store.GetClient(id); err != nil {
			t.Fatalf("GetClient(%q) unexpected error at cap: %v", id, err)
		}
	}

	// Registering the 1025th client succeeds and evicts seed_tie_a (ORDER BY created_at ASC, client_id ASC).
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
	if w2.Code != http.StatusCreated || w2.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("1025th register = %d cc=%q body=%s, want 201 no-store", w2.Code, w2.Header().Get("Cache-Control"), w2.Body.String())
	}
	var c1025 Client
	if err := json.Unmarshal(w2.Body.Bytes(), &c1025); err != nil {
		t.Fatalf("decode c1025: %v", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after 1025th register = %d, want %d", got, maxRegisteredClients)
	}
	if _, err := store.GetClient("seed_tie_a"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("GetClient(seed_tie_a) err = %v, want ErrClientNotFound", err)
	}
	for _, id := range []string{"seed_tie_b", c1025.ClientID} {
		if _, err := store.GetClient(id); err != nil {
			t.Fatalf("GetClient(%q) unexpected error after 1025th register: %v", id, err)
		}
	}

	// Direct CreateClient for #1026 evicts seed_tie_b.
	now := time.Now().UTC().Unix()
	if err := store.CreateClient(Client{
		ClientID:                "client_1026",
		ClientName:              "client_1026",
		RedirectURIs:            []string{"https://example.com/cb"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        now + 10,
	}); err != nil {
		t.Fatalf("CreateClient(client_1026) unexpected error: %v", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after client_1026 = %d, want %d", got, maxRegisteredClients)
	}
	if _, err := store.GetClient("seed_tie_b"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("GetClient(seed_tie_b) err = %v, want ErrClientNotFound", err)
	}
	for _, id := range []string{"seed_0000", "client_1026"} {
		if _, err := store.GetClient(id); err != nil {
			t.Fatalf("GetClient(%q) unexpected error after client_1026: %v", id, err)
		}
	}

	// Direct CreateClient for #1027 evicts seed_0000.
	if err := store.CreateClient(Client{
		ClientID:                "client_1027",
		ClientName:              "client_1027",
		RedirectURIs:            []string{"https://example.com/cb"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        now + 11,
	}); err != nil {
		t.Fatalf("CreateClient(client_1027) unexpected error: %v", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after client_1027 = %d, want %d", got, maxRegisteredClients)
	}
	if _, err := store.GetClient("seed_0000"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("GetClient(seed_0000) err = %v, want ErrClientNotFound", err)
	}
	for _, id := range []string{"seed_0001", "client_1027"} {
		if _, err := store.GetClient(id); err != nil {
			t.Fatalf("GetClient(%q) unexpected error after client_1027: %v", id, err)
		}
	}

	// Failed insert at cap rolls back eviction and leaves no leaked transaction.
	if err := store.CreateClient(Client{
		ClientID:                "seed_0002",
		ClientName:              "duplicate",
		RedirectURIs:            []string{"https://example.com/cb"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        now + 12,
	}); err == nil {
		t.Fatal("CreateClient with duplicate client_id expected error, got nil")
	}
	if _, err := store.GetClient("seed_0001"); err != nil {
		t.Fatalf("GetClient(seed_0001) after rollback err = %v, want nil", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after rolled-back CreateClient = %d, want %d", got, maxRegisteredClients)
	}
	if err := store.CreateClient(Client{
		ClientID:                "after_rollback",
		ClientName:              "after_rollback",
		RedirectURIs:            []string{"https://example.com/cb"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        now + 13,
	}); err != nil {
		t.Fatalf("CreateClient(after_rollback) unexpected error: %v", err)
	}
	if got := countRows(); got != maxRegisteredClients {
		t.Fatalf("row count after after_rollback = %d, want %d", got, maxRegisteredClients)
	}
}

func TestDCRConcurrentWrites(t *testing.T) {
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
	defer func() { _ = store.Close() }()

	mux := http.NewServeMux()
	RegisterRegistrationRoute(mux, store)

	// Sub-check 1: hold a WAL write lock on a separate connection while DCR registers.
	// With deferred transactions, SELECT COUNT(*) would see the old snapshot and INSERT
	// would fail immediately with SQLITE_BUSY_SNAPSHOT; BEGIN IMMEDIATE waits on busy_timeout.
	otherDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = otherDB.Close() }()
	otherDB.SetMaxOpenConns(1)
	if _, err := otherDB.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	otherConn, err := otherDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherConn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		_ = otherConn.Close()
		t.Fatal(err)
	}
	if _, err := otherConn.ExecContext(ctx, `INSERT INTO oauth_clients (client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"concurrent_other", "other", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", time.Now().UTC().Unix()); err != nil {
		_, _ = otherConn.ExecContext(ctx, `ROLLBACK`)
		_ = otherConn.Close()
		t.Fatal(err)
	}

	type regResult struct {
		status   int
		body     string
		clientID string
		err      error
	}
	resCh := make(chan regResult, 1)
	go func() {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
		res := regResult{status: w.Code, body: w.Body.String()}
		if w.Code == http.StatusCreated {
			var c Client
			if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
				res.err = err
			} else {
				res.clientID = c.ClientID
			}
		}
		resCh <- res
	}()

	time.Sleep(50 * time.Millisecond)
	if _, err := otherConn.ExecContext(ctx, `COMMIT`); err != nil {
		_, _ = otherConn.ExecContext(ctx, `ROLLBACK`)
		_ = otherConn.Close()
		t.Fatal(err)
	}
	if err := otherConn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := otherDB.Close(); err != nil {
		t.Fatal(err)
	}

	res := <-resCh
	if res.err != nil {
		t.Fatalf("decode concurrent register response: %v", res.err)
	}
	if res.status != http.StatusCreated {
		t.Fatalf("concurrent register = %d body=%s, want 201", res.status, res.body)
	}
	for _, id := range []string{"concurrent_other", res.clientID} {
		if _, err := store.GetClient(id); err != nil {
			t.Fatalf("GetClient(%q) unexpected error: %v", id, err)
		}
	}

	// Sub-check 2: concurrent DCR registrations alongside auth.Service writes.
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}

	const n = 16
	errCh := make(chan error, n+1)
	idCh := make(chan string, n)
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range n {
			if _, _, err := authSvc.IssueToken(admin.ID); err != nil {
				errCh <- fmt.Errorf("IssueToken %d: %w", i, err)
				return
			}
		}
	}()

	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, RegistrationPath, strings.NewReader(`{"redirect_uris":["https://example.com/cb"]}`)))
			if w.Code != http.StatusCreated {
				errCh <- fmt.Errorf("register %d = %d body=%s", idx, w.Code, w.Body.String())
				return
			}
			var c Client
			if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
				errCh <- fmt.Errorf("decode %d: %w", idx, err)
				return
			}
			idCh <- c.ClientID
		}(i)
	}

	wg.Wait()
	close(errCh)
	close(idCh)

	for err := range errCh {
		t.Error(err)
	}
	count := 0
	for id := range idCh {
		count++
		if _, err := store.GetClient(id); err != nil {
			t.Fatalf("GetClient(%q) unexpected error: %v", id, err)
		}
	}
	if count != n {
		t.Fatalf("registered count = %d, want %d", count, n)
	}
}
