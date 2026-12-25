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

func assertSecurityHeaders(t *testing.T, w *httptest.ResponseRecorder, wantFormActionSource string) {
	t.Helper()
	wantCSP := authorizeCSPBase
	if wantFormActionSource != "" {
		wantCSP += " " + wantFormActionSource
	}
	if got := w.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("CSP = %q, want %q", got, wantCSP)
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
	assertSecurityHeaders(t, wGet, "https:")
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
	assertSecurityHeaders(t, wBad, "https:")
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

func TestAuthorizeCSPFormAction(t *testing.T) {
	e2eCases := []struct {
		name        string
		redirectURI string
		wantSource  string
	}{
		{"https_origin", "https://client.example.com/cb", "https:"},
		{"https_with_port_and_query", "https://client.example.com:8443/cb?x=1", "https:"},
		{"https_query_with_comma", "https://client.example.com/cb?tags=a,b", "https:"},
		{"https_query_with_semicolon", "https://client.example.com/cb?a=1;b=2", "https:"},
		{"https_underscore_host", "https://my_app.internal.example/cb", "https:"},
		{"https_trailing_dot_host", "https://client.example.com./cb", "https:"},
		{"https_idn_host", "https://例え.example.com/cb", "https:"},
		{"https_ipv6_loopback", "https://[::1]:8443/cb", "https:"},
		{"http_loopback_ipv4", "http://127.0.0.1:8080/cb", "http:"},
		{"http_loopback_localhost", "http://localhost:3000/cb", "http:"},
		{"http_loopback_ipv6", "http://[::1]:9090/cb", "http:"},
		{"reverse_scheme", "com.example.app://callback", "com.example.app:"},
		{"reverse_scheme_uppercase_single_slash", "COM.Example.App-1:/cb", "com.example.app-1:"},
	}
	for _, tc := range e2eCases {
		t.Run("e2e_"+tc.name, func(t *testing.T) {
			client := Client{
				ClientID:                "hbots_client_csp",
				ClientName:              "CSP",
				RedirectURIs:            []string{tc.redirectURI},
				GrantTypes:              []string{"authorization_code"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
				ClientIDIssuedAt:        1,
			}
			mux, _, _, _ := setupAuthorizeEnv(t, client)
			q := defaultAuthQuery(client.ClientID, tc.redirectURI)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET status = %d body=%s", w.Code, w.Body.String())
			}
			assertSecurityHeaders(t, w, tc.wantSource)
		})
	}

	invalidInputs := []string{
		"",
		"https://evil.com;script-src 'unsafe-inline'/cb",
		"https://evil.com evil2.com/cb",
		"https://evil.com/cb\r\nX-Injected: 1",
		"com.example;evil://cb",
		"com.example'evil://cb",
		"myapp://cb",
		"http://example.com/cb",
		"javascript:alert(1)",
	}
	for _, raw := range invalidInputs {
		if got := buildAuthorizeCSP(raw); got != authorizeCSPBase {
			t.Errorf("buildAuthorizeCSP(%q) = %q, want %q", raw, got, authorizeCSPBase)
		}
	}

	specialCharHTTPS := []string{
		"https://evil.com;default-src*/cb",
		"https://evil.com'unsafe-inline'/cb",
		`https://evil.com"x"/cb`,
		"https://evil.com,evil2.com/cb",
		"https://client.example.com/cb?a=1;b=2,c=3",
	}
	wantHTTPS := authorizeCSPBase + " https:"
	for _, raw := range specialCharHTTPS {
		if got := buildAuthorizeCSP(raw); got != wantHTTPS {
			t.Errorf("buildAuthorizeCSP(%q) = %q, want %q", raw, got, wantHTTPS)
		}
	}
}

func TestAuthorizeLoopbackRedirectPortMatching(t *testing.T) {
	posCases := []struct {
		name       string
		registered string
		requested  string
		wantSource string
	}{
		{"ipv4_diff_port", "http://127.0.0.1:8080/cb", "http://127.0.0.1:54321/cb", "http:"},
		{"localhost_no_port_to_port_with_query", "http://localhost/cb?k=v", "http://localhost:43210/cb?k=v", "http:"},
		{"ipv6_diff_port", "http://[::1]:8080/cb", "http://[::1]:43210/cb", "http:"},
	}
	for _, tc := range posCases {
		t.Run("pos_"+tc.name, func(t *testing.T) {
			client := Client{
				ClientID:                "hbots_client_loopback",
				ClientName:              "Loopback",
				RedirectURIs:            []string{tc.registered},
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

			// GET succeeds with wildcard loopback CSP.
			q := defaultAuthQuery(client.ClientID, tc.requested)
			wGet := httptest.NewRecorder()
			mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
			if wGet.Code != http.StatusOK {
				t.Fatalf("GET status = %d body=%s", wGet.Code, wGet.Body.String())
			}
			assertSecurityHeaders(t, wGet, tc.wantSource)
			csrfCookie, csrfVal := extractCSRF(t, wGet)

			// OAuth parameter error redirects to the requested redirect_uri with actual port.
			errQ := defaultAuthQuery(client.ClientID, tc.requested)
			errQ.Set("response_type", "token")
			wErr := httptest.NewRecorder()
			mux.ServeHTTP(wErr, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+errQ.Encode(), nil))
			if wErr.Code != http.StatusFound {
				t.Fatalf("error GET status = %d body=%s", wErr.Code, wErr.Body.String())
			}
			errLoc, err := url.Parse(wErr.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			reqU, _ := url.Parse(tc.requested)
			if errLoc.Host != reqU.Host || errLoc.Path != reqU.Path || errLoc.Query().Get("error") != "unsupported_response_type" {
				t.Fatalf("error redirect = %s, want host=%s path=%s error=unsupported_response_type", errLoc.String(), reqU.Host, reqU.Path)
			}

			// POST deny redirects to the requested redirect_uri with actual port.
			denyForm := defaultAuthQuery(client.ClientID, tc.requested)
			denyForm.Set("csrf_token", csrfVal)
			denyForm.Set("action", "deny")
			reqDeny := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(denyForm.Encode()))
			reqDeny.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reqDeny.AddCookie(csrfCookie)
			wDeny := httptest.NewRecorder()
			mux.ServeHTTP(wDeny, reqDeny)
			if wDeny.Code != http.StatusFound {
				t.Fatalf("POST deny status = %d body=%s", wDeny.Code, wDeny.Body.String())
			}
			denyLoc, err := url.Parse(wDeny.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if denyLoc.Host != reqU.Host || denyLoc.Path != reqU.Path || denyLoc.Query().Get("error") != "access_denied" {
				t.Fatalf("deny redirect = %s, want host=%s path=%s error=access_denied", denyLoc.String(), reqU.Host, reqU.Path)
			}

			// POST approve redirects to the requested redirect_uri and stores requested redirect_uri in auth code.
			approveForm := defaultAuthQuery(client.ClientID, tc.requested)
			approveForm.Set("csrf_token", csrfVal)
			approveForm.Set("grant_code", grant.Code)
			approveForm.Set("action", "approve")
			reqApprove := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(approveForm.Encode()))
			reqApprove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reqApprove.AddCookie(csrfCookie)
			wApprove := httptest.NewRecorder()
			mux.ServeHTTP(wApprove, reqApprove)
			if wApprove.Code != http.StatusFound {
				t.Fatalf("POST approve status = %d body=%s", wApprove.Code, wApprove.Body.String())
			}
			appLoc, err := url.Parse(wApprove.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if appLoc.Host != reqU.Host || appLoc.Path != reqU.Path || appLoc.Query().Get("code") == "" {
				t.Fatalf("approve redirect = %s, want host=%s path=%s with code", appLoc.String(), reqU.Host, reqU.Path)
			}
			if reqU.Query().Get("k") != "" && appLoc.Query().Get("k") != reqU.Query().Get("k") {
				t.Fatalf("approve redirect lost query param: %s", appLoc.String())
			}
			ac, err := store.ConsumeAuthCode(appLoc.Query().Get("code"))
			if err != nil {
				t.Fatalf("ConsumeAuthCode: %v", err)
			}
			if ac.RedirectURI != tc.requested {
				t.Fatalf("AuthCode.RedirectURI = %q, want %q", ac.RedirectURI, tc.requested)
			}
		})
	}

	negCases := []struct {
		name       string
		registered string
		requested  string
	}{
		{"non_loopback_diff_port", "https://client.example.com:8443/cb", "https://client.example.com:9443/cb"},
		{"https_loopback_diff_port", "https://127.0.0.1:8443/cb", "https://127.0.0.1:9443/cb"},
		{"loopback_diff_path", "http://127.0.0.1:8080/cb", "http://127.0.0.1:9090/other"},
		{"loopback_diff_query", "http://127.0.0.1:8080/cb?a=1", "http://127.0.0.1:9090/cb?a=2"},
		{"loopback_ipv4_vs_localhost", "http://127.0.0.1:8080/cb", "http://localhost:8080/cb"},
		{"loopback_ipv4_vs_ipv6", "http://127.0.0.1:8080/cb", "http://[::1]:8080/cb"},
		{"loopback_port_out_of_range", "http://127.0.0.1:8080/cb", "http://127.0.0.1:99999/cb"},
		{"loopback_empty_port", "http://127.0.0.1:8080/cb", "http://127.0.0.1:/cb"},
	}
	for _, tc := range negCases {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			client := Client{
				ClientID:                "hbots_client_loopback_neg",
				ClientName:              "LoopbackNeg",
				RedirectURIs:            []string{tc.registered},
				GrantTypes:              []string{"authorization_code"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
				ClientIDIssuedAt:        1,
			}
			mux, _, _, _ := setupAuthorizeEnv(t, client)
			q := defaultAuthQuery(client.ClientID, tc.requested)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, AuthorizePath+"?"+q.Encode(), nil))
			if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
				t.Fatalf("GET (%q vs %q) = %d Location=%q, want 400 with empty Location", tc.registered, tc.requested, w.Code, w.Header().Get("Location"))
			}
		})
	}
}
