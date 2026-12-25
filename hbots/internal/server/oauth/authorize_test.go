package oauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	testPublicOrigin   = "https://as.example.com"
	validTestChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
)

func setupAuthorizeEnv(t *testing.T, client Client) (*http.ServeMux, *ClientStore, *GrantManager, string) {
	t.Helper()
	authSvc, _ := newTestAuthService(t)
	if _, err := authSvc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	user, err := authSvc.CreateUser("alice", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenClientStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if client.ClientID != "" {
		if err := store.CreateClient(client); err != nil {
			t.Fatal(err)
		}
	}
	gm := NewGrantManager()
	gm.BindAuth(authSvc)
	mux := http.NewServeMux()
	RegisterAuthorizeRoute(mux, store, gm, testPublicOrigin)
	return mux, store, gm, user.ID
}

func defaultAuthQuery(clientID, redirectURI string) url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {validTestChallenge},
		"code_challenge_method": {"S256"},
		"resource":              {testPublicOrigin + "/mcp"},
		"scope":                 {"mcp"},
		"state":                 {"xyz-123"},
	}
}

func extractCSRF(t *testing.T, w *httptest.ResponseRecorder) (*http.Cookie, string) {
	t.Helper()
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == csrfCookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatalf("missing CSRF cookie; set-cookie=%v", w.Header().Values("Set-Cookie"))
	}
	re := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	m := re.FindStringSubmatch(w.Body.String())
	if len(m) != 2 || m[1] != cookie.Value {
		t.Fatalf("CSRF hidden field mismatch: match=%v cookie=%q", m, cookie.Value)
	}
	return cookie, m[1]
}

func assertSecurityHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if got := w.Header().Get("Content-Security-Policy"); got != authorizeCSP {
		t.Fatalf("CSP = %q, want %q", got, authorizeCSP)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
}

func TestAuthorizeGetHeadersEscapingAndApprove(t *testing.T) {
	redirectURI := "https://client.example.com/cb?existing=1"
	client := Client{
		ClientID:                "hbots_client_ok",
		ClientName:              `<script>alert("x")</script>`,
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        1,
	}
	mux, store, gm, aliceID := setupAuthorizeEnv(t, client)
	grant, err := gm.Issue(aliceID)
	if err != nil {
		t.Fatal(err)
	}

	// GET renders escaped HTML page with security headers and Secure CSRF cookie on HTTPS origin.
	q := defaultAuthQuery(client.ClientID, redirectURI)
	q.Set("state", `st"><script>`)
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", wGet.Code, wGet.Body.String())
	}
	assertSecurityHeaders(t, wGet)
	body := wGet.Body.String()
	if strings.Contains(body, `<script>alert("x")</script>`) || strings.Contains(body, `st"><script>`) {
		t.Fatalf("unescaped HTML detected in body: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Fatalf("expected escaped script tag in body: %s", body)
	}
	csrfCookie, csrfVal := extractCSRF(t, wGet)
	if !csrfCookie.HttpOnly || csrfCookie.SameSite != http.SameSiteLaxMode || csrfCookie.Path != AuthorizePath || !csrfCookie.Secure {
		t.Fatalf("unexpected CSRF cookie attributes: %+v", csrfCookie)
	}

	// POST approve with valid grant code redirects with code, state, iss, preserving existing query.
	form := url.Values{}
	for k, v := range q {
		form[k] = v
	}
	form.Set("csrf_token", csrfVal)
	form.Set("grant_code", grant.Code)
	form.Set("action", "approve")
	reqPost := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(form.Encode()))
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPost.AddCookie(csrfCookie)
	wPost := httptest.NewRecorder()
	mux.ServeHTTP(wPost, reqPost)

	if wPost.Code != http.StatusFound {
		t.Fatalf("POST approve status = %d body=%s", wPost.Code, wPost.Body.String())
	}
	loc, err := url.Parse(wPost.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	lq := loc.Query()
	if loc.Scheme != "https" || loc.Host != "client.example.com" || loc.Path != "/cb" {
		t.Fatalf("unexpected redirect target: %s", loc.String())
	}
	if lq.Get("existing") != "1" || lq.Get("state") != `st"><script>` || lq.Get("iss") != testPublicOrigin || len(lq.Get("code")) != 64 {
		t.Fatalf("unexpected redirect query: %s", loc.RawQuery)
	}

	// Returned OAuth code can be consumed atomically and matches request params.
	ac, err := store.ConsumeAuthCode(lq.Get("code"))
	if err != nil {
		t.Fatalf("ConsumeAuthCode: %v", err)
	}
	if ac.ClientID != client.ClientID || ac.UserID != aliceID || ac.RedirectURI != redirectURI ||
		ac.CodeChallenge != validTestChallenge || ac.CodeChallengeMethod != "S256" ||
		ac.Resource != testPublicOrigin+"/mcp" || ac.Scope != "mcp" {
		t.Fatalf("unexpected stored AuthCode: %+v", ac)
	}
}

func TestAuthorizeDenyAndInvalidGrantCode(t *testing.T) {
	redirectURI := "https://client.example.com/cb"
	client := Client{
		ClientID:                "hbots_client_2",
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        1,
	}
	mux, _, gm, aliceID := setupAuthorizeEnv(t, client)
	validGrant, err := gm.Issue(aliceID)
	if err != nil {
		t.Fatal(err)
	}

	// Empty client_name falls back to displaying client_id.
	q := defaultAuthQuery(client.ClientID, redirectURI)
	q.Del("resource")
	q.Del("scope")
	q.Del("state")
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), client.ClientID) {
		t.Fatalf("GET fallback label failed: %d", wGet.Code)
	}
	csrfCookie, csrfVal := extractCSRF(t, wGet)

	// Invalid grant code keeps user on page with 400, no Location, and preserved form context.
	badForm := url.Values{}
	for k, v := range q {
		badForm[k] = v
	}
	badForm.Set("csrf_token", csrfVal)
	badForm.Set("grant_code", "wrong-code")
	badForm.Set("action", "approve")
	reqBad := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(badForm.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.AddCookie(csrfCookie)
	wBad := httptest.NewRecorder()
	mux.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest || wBad.Header().Get("Location") != "" {
		t.Fatalf("invalid grant = %d Location=%q", wBad.Code, wBad.Header().Get("Location"))
	}
	assertSecurityHeaders(t, wBad)
	if !strings.Contains(wBad.Body.String(), `value="`+csrfVal+`"`) || !strings.Contains(wBad.Body.String(), `value="`+validTestChallenge+`"`) || !strings.Contains(wBad.Body.String(), "授权码无效") {
		t.Fatalf("expected preserved context and error message, got: %s", wBad.Body.String())
	}

	// Deny redirects with access_denied and iss (no empty state), without consuming valid grant.
	denyForm := url.Values{}
	for k, v := range q {
		denyForm[k] = v
	}
	denyForm.Set("csrf_token", csrfVal)
	denyForm.Set("grant_code", validGrant.Code)
	denyForm.Set("action", "deny")
	reqDeny := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(denyForm.Encode()))
	reqDeny.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDeny.AddCookie(csrfCookie)
	wDeny := httptest.NewRecorder()
	mux.ServeHTTP(wDeny, reqDeny)
	if wDeny.Code != http.StatusFound {
		t.Fatalf("deny status = %d", wDeny.Code)
	}
	loc, err := url.Parse(wDeny.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Query().Get("error") != "access_denied" || loc.Query().Get("iss") != testPublicOrigin || loc.Query().Has("state") {
		t.Fatalf("unexpected deny redirect: %s", loc.String())
	}
	if _, err := gm.Consume(validGrant.Code); err != nil {
		t.Fatalf("valid grant should not be consumed on deny: %v", err)
	}
}

func TestAuthorizeSecurityAndParamValidation(t *testing.T) {
	redirectURI := "https://client.example.com/cb"
	client := Client{
		ClientID:                "hbots_client_sec",
		ClientName:              "Sec",
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        1,
	}
	mux, store, gm, aliceID := setupAuthorizeEnv(t, client)
	grant, err := gm.Issue(aliceID)
	if err != nil {
		t.Fatal(err)
	}

	// Non-GET/POST rejected with 405.
	wPut := httptest.NewRecorder()
	mux.ServeHTTP(wPut, httptest.NewRequest(http.MethodPut, AuthorizePath, nil))
	if wPut.Code != http.StatusMethodNotAllowed || wPut.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("PUT = %d Allow=%q", wPut.Code, wPut.Header().Get("Allow"))
	}

	// Open redirect protection: bad client_id or mismatched redirect_uri => 400, no Location.
	for _, tc := range []struct{ cid, ruri string }{
		{"unknown", redirectURI},
		{"", redirectURI},
		{client.ClientID, ""},
		{client.ClientID, "https://evil.example.com/cb"},
	} {
		q := defaultAuthQuery(tc.cid, tc.ruri)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
		if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Fatalf("open redirect GET (%q, %q) = %d Location=%q", tc.cid, tc.ruri, w.Code, w.Header().Get("Location"))
		}
	}

	// Obtain CSRF token for POST security checks.
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+defaultAuthQuery(client.ClientID, redirectURI).Encode(), nil))
	csrfCookie, csrfVal := extractCSRF(t, wGet)

	// CSRF failures return 403 and do not consume grant code.
	for _, tc := range []struct {
		name      string
		sendCook  bool
		formToken string
	}{
		{"missing_cookie", false, csrfVal},
		{"missing_field", true, ""},
		{"mismatch", true, "deadbeef"},
	} {
		t.Run("csrf_"+tc.name, func(t *testing.T) {
			f := defaultAuthQuery(client.ClientID, redirectURI)
			f.Set("csrf_token", tc.formToken)
			f.Set("grant_code", grant.Code)
			req := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(f.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tc.sendCook {
				req.AddCookie(csrfCookie)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden || w.Header().Get("Location") != "" {
				t.Fatalf("status = %d Location=%q, want 403", w.Code, w.Header().Get("Location"))
			}
		})
	}

	// POST with mismatched redirect_uri must return 400 without Location and without consuming grant.
	badPost := defaultAuthQuery(client.ClientID, "https://evil.example.com/cb")
	badPost.Set("csrf_token", csrfVal)
	badPost.Set("grant_code", grant.Code)
	reqBadRedirect := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(badPost.Encode()))
	reqBadRedirect.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBadRedirect.AddCookie(csrfCookie)
	wBadRedirect := httptest.NewRecorder()
	mux.ServeHTTP(wBadRedirect, reqBadRedirect)
	if wBadRedirect.Code != http.StatusBadRequest || wBadRedirect.Header().Get("Location") != "" {
		t.Fatalf("POST bad redirect = %d Location=%q", wBadRedirect.Code, wBadRedirect.Header().Get("Location"))
	}

	// Oversized POST body rejected with 413.
	reqBig := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader("pad="+strings.Repeat("a", maxAuthorizeBodyBytes+1)))
	reqBig.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wBig := httptest.NewRecorder()
	mux.ServeHTTP(wBig, reqBig)
	if wBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST = %d, want 413", wBig.Code)
	}

	// OAuth parameter errors after valid client/redirect_uri redirect with error, state, iss.
	paramTests := []struct {
		name      string
		mutate    func(url.Values)
		wantError string
	}{
		{"missing_response_type", func(v url.Values) { v.Del("response_type") }, "invalid_request"},
		{"unsupported_response_type", func(v url.Values) { v.Set("response_type", "token") }, "unsupported_response_type"},
		{"pkce_plain", func(v url.Values) { v.Set("code_challenge_method", "plain") }, "invalid_request"},
		{"pkce_missing_method", func(v url.Values) { v.Del("code_challenge_method") }, "invalid_request"},
		{"pkce_short", func(v url.Values) { v.Set("code_challenge", "abc") }, "invalid_request"},
		{"pkce_padded", func(v url.Values) { v.Set("code_challenge", strings.Repeat("a", 42)+"=") }, "invalid_request"},
		{"pkce_bad_char", func(v url.Values) { v.Set("code_challenge", strings.Repeat("a", 42)+"+") }, "invalid_request"},
		{"resource_mismatch", func(v url.Values) { v.Set("resource", "https://other.example.com/mcp") }, "invalid_target"},
		{"scope_invalid", func(v url.Values) { v.Set("scope", "admin") }, "invalid_scope"},
	}
	for _, tc := range paramTests {
		t.Run(tc.name, func(t *testing.T) {
			q := defaultAuthQuery(client.ClientID, redirectURI)
			tc.mutate(q)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
			if w.Code != http.StatusFound {
				t.Fatalf("status = %d body=%s, want 302", w.Code, w.Body.String())
			}
			loc, err := url.Parse(w.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if loc.Query().Get("error") != tc.wantError || loc.Query().Get("state") != "xyz-123" || loc.Query().Get("iss") != testPublicOrigin {
				t.Fatalf("redirect = %s, want error=%s state=xyz-123 iss=%s", loc.String(), tc.wantError, testPublicOrigin)
			}
		})
	}

	// Nil GrantManager is handled safely without panicking or redirecting.
	nilMux := http.NewServeMux()
	RegisterAuthorizeRoute(nilMux, store, nil, testPublicOrigin)
	wNilGet := httptest.NewRecorder()
	nilMux.ServeHTTP(wNilGet, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+defaultAuthQuery(client.ClientID, redirectURI).Encode(), nil))
	nc, nv := extractCSRF(t, wNilGet)
	nf := defaultAuthQuery(client.ClientID, redirectURI)
	nf.Set("csrf_token", nv)
	nf.Set("grant_code", grant.Code)
	reqNil := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(nf.Encode()))
	reqNil.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNil.AddCookie(nc)
	wNilPost := httptest.NewRecorder()
	nilMux.ServeHTTP(wNilPost, reqNil)
	if wNilPost.Code != http.StatusServiceUnavailable || wNilPost.Header().Get("Location") != "" {
		t.Fatalf("nil GrantManager POST = %d Location=%q", wNilPost.Code, wNilPost.Header().Get("Location"))
	}

	// Grant code is still untouched after all rejected requests.
	if _, err := gm.Consume(grant.Code); err != nil {
		t.Fatalf("grant code should remain valid: %v", err)
	}
}

func TestAuthorizeWithCIMDClientAndHTTPCookie(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"client_id":%q,"client_name":"CIMD Demo","redirect_uris":["https://cimd.example.com/cb"]}`, srv.URL+r.URL.Path)
	}))
	defer srv.Close()

	store := newTestCIMDStore(t, srv)
	store.now = func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) }
	mux := http.NewServeMux()
	RegisterAuthorizeRoute(mux, store, NewGrantManager(), "http://localhost:8080")

	q := defaultAuthQuery(srv.URL+"/client.json", "https://cimd.example.com/cb")
	q.Set("resource", "http://localhost:8080/mcp")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "CIMD Demo") {
		t.Fatalf("CIMD authorize GET = %d body=%s", w.Code, w.Body.String())
	}
	c, _ := extractCSRF(t, w)
	if c.Secure {
		t.Fatal("expected Secure=false for plain http origin without TLS")
	}
}
