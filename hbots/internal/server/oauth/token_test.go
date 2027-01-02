package oauth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/auth"

	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

const testCodeVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func setupTokenEnv(t *testing.T, publicURL string) (*http.ServeMux, *auth.Service, string) {
	t.Helper()
	authSvc, _ := newTestAuthService(t)
	if _, err := authSvc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	user, err := authSvc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	oauth.RegisterTokenRoute(mux, authSvc, publicURL)
	oauth.RegisterRevokeRoute(mux, authSvc)
	return mux, authSvc, user.ID
}

func postForm(mux *http.ServeMux, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func assertNoStore(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := w.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("Pragma = %q, want no-cache", got)
	}
}

func assertOAuthError(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	assertNoStore(t, w)
	if w.Code != wantStatus {
		t.Fatalf("status = %d body=%s, want %d %s", w.Code, w.Body.String(), wantStatus, wantCode)
	}
	var payload map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json error body %q: %v", w.Body.String(), err)
	}
	if payload["error"] != wantCode {
		t.Fatalf("error = %q, want %q (body=%s)", payload["error"], wantCode, w.Body.String())
	}
}

func TestTokenAndRevokeHTTPContract(t *testing.T) {
	mux, authSvc, aliceID := setupTokenEnv(t, testPublicOrigin)

	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, oauth.TokenPath, nil))
	assertNoStore(t, wGet)
	if wGet.Code != http.StatusMethodNotAllowed || wGet.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /oauth/token = %d Allow=%q", wGet.Code, wGet.Header().Get("Allow"))
	}

	badCT := httptest.NewRequest(http.MethodPost, oauth.TokenPath, strings.NewReader(`{}`))
	badCT.Header.Set("Content-Type", "application/json")
	wCT := httptest.NewRecorder()
	mux.ServeHTTP(wCT, badCT)
	assertOAuthError(t, wCT, http.StatusBadRequest, "invalid_request")

	big := url.Values{"grant_type": {"authorization_code"}, "code": {strings.Repeat("a", (16<<10)+1)}}
	assertOAuthError(t, postForm(mux, oauth.TokenPath, big), http.StatusBadRequest, "invalid_request")

	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{}), http.StatusBadRequest, "unsupported_grant_type")
	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{"grant_type": {"client_credentials"}}), http.StatusBadRequest, "unsupported_grant_type")
	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {"x"}}), http.StatusBadRequest, "invalid_request")
	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}}), http.StatusBadRequest, "invalid_request")

	code, err := authSvc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            "client_1",
		UserID:              aliceID,
		RedirectURI:         "https://client.example.com/cb",
		CodeChallenge:       pkceS256(testCodeVerifier),
		CodeChallengeMethod: "S256",
		Resource:            testPublicOrigin + "/mcp",
		Scope:               "mcp",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrong resource maps to 400 invalid_target without consuming the code.
	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
		"resource":      {"https://other.example.com/mcp"},
	}), http.StatusBadRequest, "invalid_target")

	// Valid exchange returns 200 with RFC 6749 payload and no-store headers.
	wOK := postForm(mux, oauth.TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	})
	assertNoStore(t, wOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("token exchange = %d %s", wOK.Code, wOK.Body.String())
	}
	var tok oauth.TokenResponse
	if err := json.Unmarshal(wOK.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	if tok.TokenType != "Bearer" || tok.ExpiresIn != 3600 || tok.Scope != "mcp" {
		t.Fatalf("unexpected token response: %+v", tok)
	}

	// Replay returns 400 invalid_grant and revokes family.
	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_grant")
	assertOAuthError(t, postForm(mux, oauth.TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
	}), http.StatusBadRequest, "invalid_grant")

	// Revoke endpoint contract.
	wRevGet := httptest.NewRecorder()
	mux.ServeHTTP(wRevGet, httptest.NewRequest(http.MethodGet, oauth.RevokePath, nil))
	assertNoStore(t, wRevGet)
	if wRevGet.Code != http.StatusMethodNotAllowed || wRevGet.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /oauth/revoke = %d Allow=%q", wRevGet.Code, wRevGet.Header().Get("Allow"))
	}
	assertOAuthError(t, postForm(mux, oauth.RevokePath, url.Values{}), http.StatusBadRequest, "invalid_request")
	wUnknown := postForm(mux, oauth.RevokePath, url.Values{"token": {"does-not-exist"}})
	assertNoStore(t, wUnknown)
	if wUnknown.Code != http.StatusOK {
		t.Fatalf("revoke unknown = %d %s", wUnknown.Code, wUnknown.Body.String())
	}

	// Nil authSvc returns 503.
	nilMux := http.NewServeMux()
	oauth.RegisterTokenRoute(nilMux, nil, testPublicOrigin)
	oauth.RegisterRevokeRoute(nilMux, nil)
	assertOAuthError(t, postForm(nilMux, oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"x"}}), http.StatusServiceUnavailable, "temporarily_unavailable")
	assertOAuthError(t, postForm(nilMux, oauth.RevokePath, url.Values{"token": {"x"}}), http.StatusServiceUnavailable, "temporarily_unavailable")
}

func TestTokenExchangeAndRefreshForAdminUser(t *testing.T) {
	authSvc, _ := newTestAuthService(t)
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	oauth.RegisterTokenRoute(mux, authSvc, testPublicOrigin)

	code, err := authSvc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            "client_1",
		UserID:              admin.ID,
		RedirectURI:         "https://client.example.com/cb",
		CodeChallenge:       pkceS256(testCodeVerifier),
		CodeChallengeMethod: "S256",
		Resource:            testPublicOrigin + "/mcp",
		Scope:               "mcp",
	})
	if err != nil {
		t.Fatalf("IssueOAuthAuthCode(admin): %v", err)
	}

	wEx := postForm(mux, oauth.TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	})
	if wEx.Code != http.StatusOK {
		t.Fatalf("admin token exchange = %d %s", wEx.Code, wEx.Body.String())
	}
	var tok1 oauth.TokenResponse
	if err := json.Unmarshal(wEx.Body.Bytes(), &tok1); err != nil {
		t.Fatal(err)
	}
	if u, err := authSvc.VerifyOAuthAccessToken(tok1.AccessToken, testPublicOrigin); err != nil || u.ID != admin.ID {
		t.Fatalf("VerifyOAuthAccessToken(tok1) = %+v, err=%v", u, err)
	}
	if _, err := authSvc.VerifyToken(tok1.AccessToken); err == nil {
		t.Fatal("VerifyToken must reject admin OAuth access token")
	}

	wRef := postForm(mux, oauth.TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok1.RefreshToken},
		"client_id":     {"client_1"},
	})
	if wRef.Code != http.StatusOK {
		t.Fatalf("admin token refresh = %d %s", wRef.Code, wRef.Body.String())
	}
	var tok2 oauth.TokenResponse
	if err := json.Unmarshal(wRef.Body.Bytes(), &tok2); err != nil {
		t.Fatal(err)
	}
	if u, err := authSvc.VerifyOAuthAccessToken(tok2.AccessToken, testPublicOrigin); err != nil || u.ID != admin.ID {
		t.Fatalf("VerifyOAuthAccessToken(tok2) = %+v, err=%v", u, err)
	}
	if _, err := authSvc.VerifyToken(tok2.AccessToken); err == nil {
		t.Fatal("VerifyToken must reject refreshed admin OAuth access token")
	}
}
