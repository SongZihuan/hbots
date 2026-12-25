package oauth

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
)

const testCodeVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func setupTokenEnvWithDB(t *testing.T, publicURL string) (*http.ServeMux, *ClientStore, *auth.Service, string, string, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	authSvc, err := auth.NewService(auth.Config{DBPath: dbPath, SignKey: []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	user, err := authSvc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	mux := http.NewServeMux()
	RegisterTokenRoute(mux, store, authSvc, publicURL)
	RegisterRevokeRoute(mux, store)
	return mux, store, authSvc, user.ID, admin.ID, dbPath
}

func setupTokenEnv(t *testing.T, publicURL string) (*http.ServeMux, *ClientStore, *auth.Service, string, string) {
	t.Helper()
	mux, store, authSvc, userID, adminID, _ := setupTokenEnvWithDB(t, publicURL)
	return mux, store, authSvc, userID, adminID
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

func TestTokenAuthorizationCodeHashOnlyAndErrors(t *testing.T) {
	mux, store, authSvc, aliceID, adminID := setupTokenEnv(t, testPublicOrigin)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// Non-POST returns 405 with Allow: POST and no-store headers.
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, TokenPath, nil))
	assertNoStore(t, wGet)
	if wGet.Code != http.StatusMethodNotAllowed || wGet.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /oauth/token = %d Allow=%q", wGet.Code, wGet.Header().Get("Allow"))
	}

	// Wrong Content-Type.
	badCT := httptest.NewRequest(http.MethodPost, TokenPath, strings.NewReader(`{}`))
	badCT.Header.Set("Content-Type", "application/json")
	wCT := httptest.NewRecorder()
	mux.ServeHTTP(wCT, badCT)
	assertOAuthError(t, wCT, http.StatusBadRequest, "invalid_request")

	// Oversized form (>16 KiB).
	big := url.Values{"grant_type": {"authorization_code"}, "code": {strings.Repeat("a", maxTokenBodyBytes+1)}}
	assertOAuthError(t, postForm(mux, TokenPath, big), http.StatusBadRequest, "invalid_request")

	// Missing and unsupported grant_type.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{}), http.StatusBadRequest, "unsupported_grant_type")
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{"grant_type": {"client_credentials"}}), http.StatusBadRequest, "unsupported_grant_type")

	// Missing required parameters.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {"x"}}), http.StatusBadRequest, "invalid_request")

	// Helper to issue an auth code.
	issue := func(userID, resource string) string {
		t.Helper()
		c, err := store.IssueAuthCode(AuthCode{
			ClientID:            "client_1",
			UserID:              userID,
			RedirectURI:         "https://client.example.com/cb",
			CodeChallenge:       pkceS256(testCodeVerifier),
			CodeChallengeMethod: "S256",
			Resource:            resource,
			Scope:               "mcp",
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Omitted resource in both authorize and token succeeds.
	code := issue(aliceID, "")
	wOK := postForm(mux, TokenPath, url.Values{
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
	var tok TokenResponse
	if err := json.Unmarshal(wOK.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	if tok.TokenType != "Bearer" || tok.ExpiresIn != 3600 || tok.Scope != "mcp" || len(tok.AccessToken) != 64 || len(tok.RefreshToken) != 64 {
		t.Fatalf("unexpected token response: %+v", tok)
	}

	// Verify only SHA-256 hashes are stored, never plaintext tokens.
	var storedAccess, storedRefresh, storedResource string
	if err := store.db.QueryRow(`SELECT token_hash, resource FROM oauth_access_tokens`).Scan(&storedAccess, &storedResource); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT token_hash FROM oauth_refresh_tokens`).Scan(&storedRefresh); err != nil {
		t.Fatal(err)
	}
	if storedAccess != tokenHash(tok.AccessToken) || storedAccess == tok.AccessToken {
		t.Fatalf("access token hash mismatch")
	}
	if storedRefresh != tokenHash(tok.RefreshToken) || storedRefresh == tok.RefreshToken {
		t.Fatalf("refresh token hash mismatch")
	}
	if storedResource != testPublicOrigin+"/mcp" {
		t.Fatalf("stored resource = %q, want %q", storedResource, testPublicOrigin+"/mcp")
	}

	// auth.Service writes must leave oauth_access_tokens and oauth_refresh_tokens untouched.
	if _, _, err := authSvc.IssueToken(adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LookupAccessToken(tok.AccessToken); err != nil {
		t.Fatalf("LookupAccessToken after authSvc write: %v", err)
	}

	// Reusing the same authorization code fails.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_grant")

	// client_id / redirect_uri mismatch.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issue(aliceID, testPublicOrigin+"/mcp")},
		"client_id":     {"wrong"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_grant")
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issue(aliceID, testPublicOrigin+"/mcp")},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/other"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_grant")

	// Wrong PKCE verifier, too short, too long, invalid charset.
	for _, badVerifier := range []string{
		strings.Repeat("x", 43),
		strings.Repeat("a", 42),
		strings.Repeat("a", 129),
		strings.Repeat("a", 42) + "!",
	} {
		assertOAuthError(t, postForm(mux, TokenPath, url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {issue(aliceID, testPublicOrigin+"/mcp")},
			"client_id":     {"client_1"},
			"redirect_uri":  {"https://client.example.com/cb"},
			"code_verifier": {badVerifier},
		}), http.StatusBadRequest, "invalid_grant")
	}

	// Wrong resource in token request or stored auth code.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issue(aliceID, "")},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
		"resource":      {"https://other.example.com/mcp"},
	}), http.StatusBadRequest, "invalid_target")
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issue(aliceID, "https://other.example.com/mcp")},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_target")

	// Admin user cannot exchange auth code.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {issue(adminID, "")},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_grant")

	// Frozen user cannot exchange auth code.
	frozenCode := issue(aliceID, "")
	if _, err := authSvc.FreezeUser(aliceID); err != nil {
		t.Fatal(err)
	}
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {frozenCode},
		"client_id":     {"client_1"},
		"redirect_uri":  {"https://client.example.com/cb"},
		"code_verifier": {testCodeVerifier},
	}), http.StatusBadRequest, "invalid_grant")
}

func TestRefreshRotationReuseRevokesFamilyAndRevokeEndpoint(t *testing.T) {
	mux, store, authSvc, aliceID, _ := setupTokenEnv(t, testPublicOrigin)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// Issue initial pair.
	pair1, err := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}

	// Missing refresh_token.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{"grant_type": {"refresh_token"}}), http.StatusBadRequest, "invalid_request")

	// client_id mismatch fails without revoking family.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair1.RefreshToken},
		"client_id":     {"other_client"},
	}), http.StatusBadRequest, "invalid_grant")

	// Rotate succeeds.
	wRot := postForm(mux, TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair1.RefreshToken},
		"client_id":     {"client_1"},
	})
	assertNoStore(t, wRot)
	if wRot.Code != http.StatusOK {
		t.Fatalf("refresh = %d %s", wRot.Code, wRot.Body.String())
	}
	var pair2 TokenResponse
	if err := json.Unmarshal(wRot.Body.Bytes(), &pair2); err != nil {
		t.Fatal(err)
	}
	if pair2.AccessToken == pair1.AccessToken || pair2.RefreshToken == pair1.RefreshToken {
		t.Fatal("refresh rotation must issue new tokens")
	}

	// Reusing old refresh_token commits family-wide revocation and returns invalid_grant.
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair1.RefreshToken},
	}), http.StatusBadRequest, "invalid_grant")
	if _, err := store.LookupAccessToken(pair1.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("pair1 access token should be revoked, got %v", err)
	}
	if _, err := store.LookupAccessToken(pair2.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("pair2 access token should be revoked after family reuse, got %v", err)
	}
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair2.RefreshToken},
	}), http.StatusBadRequest, "invalid_grant")

	// Concurrent refresh attempts allow exactly one success and revoke the family on the second call.
	pairC, err := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	var okCount atomic.Int64
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := postForm(mux, TokenPath, url.Values{
				"grant_type":    {"refresh_token"},
				"refresh_token": {pairC.RefreshToken},
			})
			if w.Code == http.StatusOK {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("concurrent refresh successes = %d, want 1", okCount.Load())
	}

	// Expired refresh token fails.
	pairExp, err := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(DefaultRefreshTokenTTL)
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pairExp.RefreshToken},
	}), http.StatusBadRequest, "invalid_grant")

	// /oauth/revoke: 405 on GET, 400 on missing token, 200 on unknown token.
	wRevGet := httptest.NewRecorder()
	mux.ServeHTTP(wRevGet, httptest.NewRequest(http.MethodGet, RevokePath, nil))
	assertNoStore(t, wRevGet)
	if wRevGet.Code != http.StatusMethodNotAllowed || wRevGet.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /oauth/revoke = %d Allow=%q", wRevGet.Code, wRevGet.Header().Get("Allow"))
	}
	assertOAuthError(t, postForm(mux, RevokePath, url.Values{}), http.StatusBadRequest, "invalid_request")
	wUnknown := postForm(mux, RevokePath, url.Values{"token": {"does-not-exist"}})
	assertNoStore(t, wUnknown)
	if wUnknown.Code != http.StatusOK {
		t.Fatalf("revoke unknown = %d %s", wUnknown.Code, wUnknown.Body.String())
	}

	// Revoke access token only invalidates that access token, not its refresh token.
	pairRevA, err := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	if w := postForm(mux, RevokePath, url.Values{"token": {pairRevA.AccessToken}, "token_type_hint": {"refresh_token"}}); w.Code != http.StatusOK {
		t.Fatalf("revoke access (wrong hint) = %d %s", w.Code, w.Body.String())
	}
	if _, err := store.LookupAccessToken(pairRevA.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected revoked access token, got %v", err)
	}
	if w := postForm(mux, TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {pairRevA.RefreshToken}}); w.Code != http.StatusOK {
		t.Fatalf("refresh after access-only revoke = %d %s", w.Code, w.Body.String())
	}

	// Revoke refresh token revokes the entire family (including newly rotated access tokens).
	pairRevR, err := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	if w := postForm(mux, RevokePath, url.Values{"token": {pairRevR.RefreshToken}, "token_type_hint": {"access_token"}}); w.Code != http.StatusOK {
		t.Fatalf("revoke refresh (wrong hint) = %d %s", w.Code, w.Body.String())
	}
	if _, err := store.LookupAccessToken(pairRevR.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("access token should be revoked with refresh family, got %v", err)
	}
	assertOAuthError(t, postForm(mux, TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {pairRevR.RefreshToken}}), http.StatusBadRequest, "invalid_grant")

	// AccessTokenVerifier enforces binding, audience, expiry, active status, and non-admin role.
	verifier := NewAccessTokenVerifier(testPublicOrigin)
	if _, err := verifier.Verify("anything"); err == nil {
		t.Fatal("unbound verifier must reject")
	}
	verifier.Bind(store, authSvc)
	pairV, err := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	id, err := verifier.Verify(pairV.AccessToken)
	if err != nil || id.ID != aliceID || id.Name != "alice" || id.Status != "active" {
		t.Fatalf("verifier.Verify = %+v, err=%v", id, err)
	}
	pairBadRes, err := store.IssueTokenPair("client_1", aliceID, "https://other.example.com/mcp", "mcp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(pairBadRes.AccessToken); err == nil {
		t.Fatal("verifier must reject mismatched resource audience")
	}
	if _, err := authSvc.FreezeUser(aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(pairV.AccessToken); err == nil {
		t.Fatal("verifier must reject frozen user")
	}
	if _, err := authSvc.UnfreezeUser(aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.SetRoles(aliceID, []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(pairV.AccessToken); err == nil {
		t.Fatal("verifier must reject user promoted to admin")
	}
}

func TestAuthCodeReplayRevokesTokenFamilyAndEdgeCases(t *testing.T) {
	mux, store, authSvc, aliceID, _ := setupTokenEnv(t, testPublicOrigin)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	verifier := NewAccessTokenVerifier(testPublicOrigin)
	verifier.Bind(store, authSvc)

	issue := func() string {
		t.Helper()
		c, err := store.IssueAuthCode(AuthCode{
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
		return c
	}
	exchange := func(code, codeVerifier string) *httptest.ResponseRecorder {
		t.Helper()
		return postForm(mux, TokenPath, url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"client_id":     {"client_1"},
			"redirect_uri":  {"https://client.example.com/cb"},
			"code_verifier": {codeVerifier},
			"resource":      {testPublicOrigin + "/mcp"},
		})
	}
	refresh := func(rt string) *httptest.ResponseRecorder {
		t.Helper()
		return postForm(mux, TokenPath, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {rt},
			"client_id":     {"client_1"},
		})
	}

	// 1. Exchange codeA -> tokA1 and confirm family_id linkage without plaintext tokens.
	codeA := issue()
	wA1 := exchange(codeA, testCodeVerifier)
	if wA1.Code != http.StatusOK {
		t.Fatalf("exchange codeA = %d %s", wA1.Code, wA1.Body.String())
	}
	var tokA1 TokenResponse
	if err := json.Unmarshal(wA1.Body.Bytes(), &tokA1); err != nil {
		t.Fatal(err)
	}
	var codeFamily, accessFamily, refreshFamily sql.NullString
	if err := store.db.QueryRow(`SELECT family_id FROM oauth_auth_codes WHERE code_hash = ?`, authCodeHash(codeA)).Scan(&codeFamily); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT family_id FROM oauth_access_tokens WHERE token_hash = ?`, tokenHash(tokA1.AccessToken)).Scan(&accessFamily); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT family_id FROM oauth_refresh_tokens WHERE token_hash = ?`, tokenHash(tokA1.RefreshToken)).Scan(&refreshFamily); err != nil {
		t.Fatal(err)
	}
	if !codeFamily.Valid || codeFamily.String == "" || codeFamily.String != accessFamily.String || codeFamily.String != refreshFamily.String {
		t.Fatalf("family_id mismatch: code=%v access=%v refresh=%v", codeFamily, accessFamily, refreshFamily)
	}
	if codeFamily.String == tokA1.AccessToken || codeFamily.String == tokA1.RefreshToken {
		t.Fatal("oauth_auth_codes.family_id must not store plaintext tokens")
	}

	// 2. Rotate tokA1.RefreshToken -> tokA2 (same family).
	wA2 := refresh(tokA1.RefreshToken)
	if wA2.Code != http.StatusOK {
		t.Fatalf("refresh tokA1 = %d %s", wA2.Code, wA2.Body.String())
	}
	var tokA2 TokenResponse
	if err := json.Unmarshal(wA2.Body.Bytes(), &tokA2); err != nil {
		t.Fatal(err)
	}

	// 3. Issue and exchange unrelated codeB -> tokB.
	codeB := issue()
	wB := exchange(codeB, testCodeVerifier)
	if wB.Code != http.StatusOK {
		t.Fatalf("exchange codeB = %d %s", wB.Code, wB.Body.String())
	}
	var tokB TokenResponse
	if err := json.Unmarshal(wB.Body.Bytes(), &tokB); err != nil {
		t.Fatal(err)
	}

	// 4. Unknown code is rejected without revoking tokA2 or tokB.
	assertOAuthError(t, exchange("unknown-code", testCodeVerifier), http.StatusBadRequest, "invalid_grant")
	if _, err := store.LookupAccessToken(tokA2.AccessToken); err != nil {
		t.Fatalf("tokA2 unexpectedly revoked after unknown code: %v", err)
	}
	if _, err := store.LookupAccessToken(tokB.AccessToken); err != nil {
		t.Fatalf("tokB unexpectedly revoked after unknown code: %v", err)
	}

	// 5. Unconsumed expired code is rejected without revoking tokA2 or tokB.
	expCode := issue()
	now = now.Add(DefaultAuthCodeTTL + time.Second)
	assertOAuthError(t, exchange(expCode, testCodeVerifier), http.StatusBadRequest, "invalid_grant")
	if _, err := store.LookupAccessToken(tokA2.AccessToken); err != nil {
		t.Fatalf("tokA2 unexpectedly revoked after expired code: %v", err)
	}
	if _, err := store.LookupAccessToken(tokB.AccessToken); err != nil {
		t.Fatalf("tokB unexpectedly revoked after expired code: %v", err)
	}

	// 6. Wrong PKCE does not consume the code and leaves consumed_at and family_id NULL without revoking other families.
	pkceFailCode := issue()
	assertOAuthError(t, exchange(pkceFailCode, strings.Repeat("x", 43)), http.StatusBadRequest, "invalid_grant")
	var pkceConsumedAt sql.NullInt64
	var pkceFamily sql.NullString
	if err := store.db.QueryRow(`SELECT consumed_at, family_id FROM oauth_auth_codes WHERE code_hash = ?`, authCodeHash(pkceFailCode)).Scan(&pkceConsumedAt, &pkceFamily); err != nil {
		t.Fatal(err)
	}
	if pkceConsumedAt.Valid || pkceFamily.Valid {
		t.Fatalf("expected NULL consumed_at and family_id after PKCE failure, got consumed_at=%v family_id=%v", pkceConsumedAt, pkceFamily)
	}
	if _, err := store.LookupAccessToken(tokA2.AccessToken); err != nil {
		t.Fatalf("tokA2 unexpectedly revoked after PKCE failure: %v", err)
	}
	if _, err := store.LookupAccessToken(tokB.AccessToken); err != nil {
		t.Fatalf("tokB unexpectedly revoked after PKCE failure: %v", err)
	}

	// 7. Issuing a new code (cleanup) after codeA TTL must retain codeA while its family is active.
	now = now.Add(2 * time.Minute)
	_ = issue()
	var retained int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_auth_codes WHERE code_hash = ?`, authCodeHash(codeA)).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if retained != 1 {
		t.Fatalf("expected codeA row to be retained while token family is active, got count=%d", retained)
	}

	// Replaying codeA revokes the entire family (tokA1 and tokA2) and returns 400 invalid_grant.
	assertOAuthError(t, exchange(codeA, testCodeVerifier), http.StatusBadRequest, "invalid_grant")

	// 8. Both access tokens and both refresh tokens in codeA's family are invalid.
	for name, at := range map[string]string{"tokA1": tokA1.AccessToken, "tokA2": tokA2.AccessToken} {
		if _, err := store.LookupAccessToken(at); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("%s access token should be revoked, got %v", name, err)
		}
		if _, err := verifier.Verify(at); err == nil {
			t.Fatalf("%s access token should fail Verify", name)
		}
	}
	assertOAuthError(t, refresh(tokA1.RefreshToken), http.StatusBadRequest, "invalid_grant")
	assertOAuthError(t, refresh(tokA2.RefreshToken), http.StatusBadRequest, "invalid_grant")

	// 9. Unrelated tokB remains valid.
	if _, err := verifier.Verify(tokB.AccessToken); err != nil {
		t.Fatalf("unrelated tokB access token should remain valid, got %v", err)
	}
	if w := refresh(tokB.RefreshToken); w.Code != http.StatusOK {
		t.Fatalf("unrelated tokB refresh should remain valid, got %d %s", w.Code, w.Body.String())
	}
}

func TestAuthCodeExchangeSingleTxAtomicAndConcurrentReplay(t *testing.T) {
	mux, store, authSvc, aliceID, _, dbPath := setupTokenEnvWithDB(t, testPublicOrigin)
	fixedNow := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return fixedNow }

	// Open second connection before any BEGIN IMMEDIATE hook pauses writes.
	store2, err := OpenClientStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	store2.now = func() time.Time { return fixedNow }

	verifier := NewAccessTokenVerifier(testPublicOrigin)
	verifier.Bind(store, authSvc)

	issue := func() string {
		t.Helper()
		c, iErr := store.IssueAuthCode(AuthCode{
			ClientID:            "client_1",
			UserID:              aliceID,
			RedirectURI:         "https://client.example.com/cb",
			CodeChallenge:       pkceS256(testCodeVerifier),
			CodeChallengeMethod: "S256",
			Resource:            testPublicOrigin + "/mcp",
			Scope:               "mcp",
		})
		if iErr != nil {
			t.Fatal(iErr)
		}
		return c
	}
	exchange := func(code string) *httptest.ResponseRecorder {
		t.Helper()
		return postForm(mux, TokenPath, url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"client_id":     {"client_1"},
			"redirect_uri":  {"https://client.example.com/cb"},
			"code_verifier": {testCodeVerifier},
			"resource":      {testPublicOrigin + "/mcp"},
		})
	}
	refresh := func(rt string) *httptest.ResponseRecorder {
		t.Helper()
		return postForm(mux, TokenPath, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {rt},
			"client_id":     {"client_1"},
		})
	}

	// 1. Single-tx atomicity & cross-connection replay while first tx is uncommitted.
	t.Run("single_tx_atomicity_and_cross_conn_replay", func(t *testing.T) {
		code1 := issue()
		inTxCh := make(chan struct{})
		releaseCommitCh := make(chan struct{})
		replayValidatedCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCommitCh) }) }
		defer release()

		store.beforeExchangeCommitHook = func() {
			close(inTxCh)
			<-releaseCommitCh
		}
		defer func() { store.beforeExchangeCommitHook = nil }()

		var w1 *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			w1 = exchange(code1)
		}()

		<-inTxCh

		// Uncommitted update must not expose consumed_at without family_id.
		var midConsumed sql.NullInt64
		var midFamily sql.NullString
		if qErr := store2.db.QueryRow(`SELECT consumed_at, family_id FROM oauth_auth_codes WHERE code_hash = ?`, authCodeHash(code1)).Scan(&midConsumed, &midFamily); qErr != nil {
			t.Fatal(qErr)
		}
		if midConsumed.Valid || midFamily.Valid {
			t.Fatalf("expected uncommitted consumed_at and family_id to remain NULL, got consumed_at=%v family_id=%v", midConsumed, midFamily)
		}

		var replayErr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, replayErr = store2.ExchangeAuthCode(code1, func(ac AuthCode) (string, error) {
				close(replayValidatedCh)
				return testPublicOrigin + "/mcp", nil
			})
		}()

		<-replayValidatedCh
		time.Sleep(20 * time.Millisecond)
		release()
		wg.Wait()

		if w1 == nil || w1.Code != http.StatusOK {
			t.Fatalf("first exchange = %v, want 200 OK", w1)
		}
		var tok1 TokenResponse
		if uErr := json.Unmarshal(w1.Body.Bytes(), &tok1); uErr != nil {
			t.Fatal(uErr)
		}
		if !errors.Is(replayErr, ErrInvalidAuthCode) {
			t.Fatalf("cross-conn replay err = %v, want ErrInvalidAuthCode", replayErr)
		}

		var doneConsumed sql.NullInt64
		var doneFamily, accessFamily sql.NullString
		if qErr := store.db.QueryRow(`SELECT consumed_at, family_id FROM oauth_auth_codes WHERE code_hash = ?`, authCodeHash(code1)).Scan(&doneConsumed, &doneFamily); qErr != nil {
			t.Fatal(qErr)
		}
		if qErr := store.db.QueryRow(`SELECT family_id FROM oauth_access_tokens WHERE token_hash = ?`, tokenHash(tok1.AccessToken)).Scan(&accessFamily); qErr != nil {
			t.Fatal(qErr)
		}
		if !doneConsumed.Valid || !doneFamily.Valid || doneFamily.String == "" || doneFamily.String != accessFamily.String {
			t.Fatalf("committed state mismatch: consumed_at=%v code_family=%v access_family=%v", doneConsumed, doneFamily, accessFamily)
		}
		if _, lErr := store.LookupAccessToken(tok1.AccessToken); !errors.Is(lErr, ErrInvalidToken) {
			t.Fatalf("tok1 access token should be revoked after concurrent replay, got %v", lErr)
		}
		if _, vErr := verifier.Verify(tok1.AccessToken); vErr == nil {
			t.Fatal("tok1 access token should fail Verify after concurrent replay")
		}
		assertOAuthError(t, refresh(tok1.RefreshToken), http.StatusBadRequest, "invalid_grant")
	})

	// 2. Concurrent HTTP POST /oauth/token replays allow one 200 and revoke that family.
	t.Run("concurrent_http_replays", func(t *testing.T) {
		concCode := issue()
		startCh := make(chan struct{})
		var okCount, invalidGrantCount atomic.Int64
		var mu sync.Mutex
		var tokConc TokenResponse
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-startCh
				w := exchange(concCode)
				switch w.Code {
				case http.StatusOK:
					var tok TokenResponse
					if uErr := json.Unmarshal(w.Body.Bytes(), &tok); uErr != nil {
						t.Errorf("unmarshal token: %v", uErr)
						return
					}
					okCount.Add(1)
					mu.Lock()
					tokConc = tok
					mu.Unlock()
				case http.StatusBadRequest:
					var payload map[string]string
					if uErr := json.Unmarshal(w.Body.Bytes(), &payload); uErr != nil || payload["error"] != "invalid_grant" {
						t.Errorf("unexpected 400 body: %s (err=%v)", w.Body.String(), uErr)
						return
					}
					invalidGrantCount.Add(1)
				default:
					t.Errorf("unexpected status %d body=%s", w.Code, w.Body.String())
				}
			}()
		}
		close(startCh)
		wg.Wait()

		if okCount.Load() != 1 || invalidGrantCount.Load() != 7 {
			t.Fatalf("concurrent HTTP results: ok=%d invalid_grant=%d, want 1 and 7", okCount.Load(), invalidGrantCount.Load())
		}
		if _, lErr := store.LookupAccessToken(tokConc.AccessToken); !errors.Is(lErr, ErrInvalidToken) {
			t.Fatalf("tokConc access token should be revoked after concurrent replay, got %v", lErr)
		}
		if _, vErr := verifier.Verify(tokConc.AccessToken); vErr == nil {
			t.Fatal("tokConc access token should fail Verify after concurrent replay")
		}
		assertOAuthError(t, refresh(tokConc.RefreshToken), http.StatusBadRequest, "invalid_grant")
	})

	// 3. Fallback defense when a consumed code has no family_id yet.
	t.Run("fallback_consumed_without_family", func(t *testing.T) {
		tokOther, oErr := store.IssueTokenPair("client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
		if oErr != nil {
			t.Fatal(oErr)
		}
		fallbackCode := issue()
		if _, cErr := store.ConsumeAuthCode(fallbackCode); cErr != nil {
			t.Fatal(cErr)
		}

		// Replay poisons the unlinked consumed row with authCodeReplaySentinel.
		assertOAuthError(t, exchange(fallbackCode), http.StatusBadRequest, "invalid_grant")
		var sentinel sql.NullString
		if qErr := store.db.QueryRow(`SELECT family_id FROM oauth_auth_codes WHERE code_hash = ?`, authCodeHash(fallbackCode)).Scan(&sentinel); qErr != nil {
			t.Fatal(qErr)
		}
		if !sentinel.Valid || sentinel.String != authCodeReplaySentinel {
			t.Fatalf("family_id = %v, want %q", sentinel, authCodeReplaySentinel)
		}

		var accessBefore, refreshBefore int
		if qErr := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_access_tokens`).Scan(&accessBefore); qErr != nil {
			t.Fatal(qErr)
		}
		if qErr := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_refresh_tokens`).Scan(&refreshBefore); qErr != nil {
			t.Fatal(qErr)
		}

		resp, familyID, iErr := store.IssueTokenPairForAuthCode(fallbackCode, "client_1", aliceID, testPublicOrigin+"/mcp", "mcp")
		if !errors.Is(iErr, ErrInvalidAuthCode) || resp != (TokenResponse{}) || familyID != "" {
			t.Fatalf("IssueTokenPairForAuthCode = (%+v, %q, %v), want empty and ErrInvalidAuthCode", resp, familyID, iErr)
		}

		var accessAfter, refreshAfter int
		if qErr := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_access_tokens`).Scan(&accessAfter); qErr != nil {
			t.Fatal(qErr)
		}
		if qErr := store.db.QueryRow(`SELECT COUNT(*) FROM oauth_refresh_tokens`).Scan(&refreshAfter); qErr != nil {
			t.Fatal(qErr)
		}
		if accessAfter != accessBefore || refreshAfter != refreshBefore {
			t.Fatalf("token rows leaked: access %d->%d, refresh %d->%d", accessBefore, accessAfter, refreshBefore, refreshAfter)
		}

		if _, vErr := verifier.Verify(tokOther.AccessToken); vErr != nil {
			t.Fatalf("unrelated tokOther should remain valid, got %v", vErr)
		}
	})
}
