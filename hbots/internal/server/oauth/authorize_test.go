package oauth_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/auth"

	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

const (
	testPublicOrigin      = "https://as.example.com"
	validTestChallenge    = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	testCSRFCookieName    = "hbots_oauth_csrf"
	maxAuthorizeFormBytes = 16 << 10
)

func registerClientForAuthorize(t *testing.T, name string, redirectURIs []string) (*http.ServeMux, *auth.Service, auth.OAuthClient, string) {
	t.Helper()
	authSvc, _ := newTestAuthService(t)
	if _, err := authSvc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	user, err := authSvc.CreateUser("alice", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := authSvc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:   name,
		RedirectURIs: redirectURIs,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	oauth.RegisterAuthorizeRoute(mux, authSvc, oauth.NewClientResolver(authSvc), testPublicOrigin)
	return mux, authSvc, client, user.ID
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
		if c.Name == testCSRFCookieName {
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

var (
	authorizeCSPPattern    = regexp.MustCompile(`^default-src 'none'; style-src 'unsafe-inline'; script-src 'nonce-([0-9a-f]{32})'; frame-ancestors 'none'$`)
	authorizeScriptPattern = regexp.MustCompile(`<script nonce="([^"]+)">`)
)

func assertSecurityHeaders(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	gotCSP := w.Header().Get("Content-Security-Policy")
	if strings.Contains(gotCSP, "form-action") {
		t.Fatalf("CSP %q must not contain form-action", gotCSP)
	}
	cspMatch := authorizeCSPPattern.FindStringSubmatch(gotCSP)
	if len(cspMatch) != 2 {
		t.Fatalf("CSP %q does not match expected nonce policy", gotCSP)
	}
	nonce := cspMatch[1]
	scriptMatches := authorizeScriptPattern.FindAllStringSubmatch(w.Body.String(), -1)
	if len(scriptMatches) != 1 || scriptMatches[0][1] != nonce {
		t.Fatalf("script nonce matches = %v, want single match with %q", scriptMatches, nonce)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
	return nonce
}

func TestAuthorizeGetHeadersEscapingAndApprove(t *testing.T) {
	redirectURI := "https://client.example.com/cb?existing=1"
	mux, authSvc, client, aliceID := registerClientForAuthorize(t, `<script>alert("x")</script>`, []string{redirectURI})
	grant, err := authSvc.IssueOAuthGrant(aliceID)
	if err != nil {
		t.Fatal(err)
	}

	q := defaultAuthQuery(client.ClientID, redirectURI)
	q.Set("state", `st"><script>`)
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+q.Encode(), nil))
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", wGet.Code, wGet.Body.String())
	}
	assertSecurityHeaders(t, wGet)
	body := wGet.Body.String()
	if strings.Contains(body, `<script>alert("x")</script>`) || strings.Contains(body, `st"><script>`) {
		t.Fatalf("unescaped HTML detected in body: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") || !strings.Contains(body, "hbots ops auth oauth grant") {
		t.Fatalf("expected escaped script tag and ops grant prompt in body: %s", body)
	}
	csrfCookie, csrfVal := extractCSRF(t, wGet)
	if !csrfCookie.HttpOnly || csrfCookie.SameSite != http.SameSiteLaxMode || csrfCookie.Path != oauth.AuthorizePath || !csrfCookie.Secure {
		t.Fatalf("unexpected CSRF cookie attributes: %+v", csrfCookie)
	}

	form := url.Values{}
	for k, v := range q {
		form[k] = v
	}
	form.Set("csrf_token", csrfVal)
	form.Set("grant_code", grant.Code)
	form.Set("action", "approve")
	reqPost := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader(form.Encode()))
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
	if lq.Get("existing") != "1" || lq.Get("state") != `st"><script>` || lq.Get("iss") != testPublicOrigin || len(lq.Get("code")) != 64 {
		t.Fatalf("unexpected redirect query: %s", loc.RawQuery)
	}
}

func TestAuthorizeDenyAndInvalidGrantCode(t *testing.T) {
	redirectURI := "https://client.example.com/cb"
	mux, authSvc, client, aliceID := registerClientForAuthorize(t, "", []string{redirectURI})
	validGrant, err := authSvc.IssueOAuthGrant(aliceID)
	if err != nil {
		t.Fatal(err)
	}

	q := defaultAuthQuery(client.ClientID, redirectURI)
	q.Del("resource")
	q.Del("scope")
	q.Del("state")
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+q.Encode(), nil))
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), client.ClientID) {
		t.Fatalf("GET fallback label failed: %d", wGet.Code)
	}
	getNonce := assertSecurityHeaders(t, wGet)
	csrfCookie, csrfVal := extractCSRF(t, wGet)

	badForm := url.Values{}
	for k, v := range q {
		badForm[k] = v
	}
	badForm.Set("csrf_token", csrfVal)
	badForm.Set("grant_code", "wrong-code")
	badForm.Set("action", "approve")
	reqBad := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader(badForm.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.AddCookie(csrfCookie)
	wBad := httptest.NewRecorder()
	mux.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest || wBad.Header().Get("Location") != "" {
		t.Fatalf("invalid grant = %d Location=%q", wBad.Code, wBad.Header().Get("Location"))
	}
	postNonce := assertSecurityHeaders(t, wBad)
	if postNonce == getNonce {
		t.Fatalf("expected distinct nonce on POST rerender, both were %q", postNonce)
	}
	if !strings.Contains(wBad.Body.String(), "授权码无效") {
		t.Fatalf("expected invalid grant message, got: %s", wBad.Body.String())
	}

	denyForm := url.Values{}
	for k, v := range q {
		denyForm[k] = v
	}
	denyForm.Set("csrf_token", csrfVal)
	denyForm.Set("grant_code", validGrant.Code)
	denyForm.Set("action", "deny")
	reqDeny := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader(denyForm.Encode()))
	reqDeny.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDeny.AddCookie(csrfCookie)
	wDeny := httptest.NewRecorder()
	mux.ServeHTTP(wDeny, reqDeny)
	if wDeny.Code != http.StatusFound {
		t.Fatalf("deny status = %d", wDeny.Code)
	}
	loc, _ := url.Parse(wDeny.Header().Get("Location"))
	if loc.Query().Get("error") != "access_denied" || loc.Query().Get("iss") != testPublicOrigin || loc.Query().Has("state") {
		t.Fatalf("unexpected deny redirect: %s", loc.String())
	}
	if _, err := authSvc.ConsumeOAuthGrant(validGrant.Code); err != nil {
		t.Fatalf("valid grant should not be consumed on deny: %v", err)
	}
}

func TestAuthorizeSecurityAndParamValidation(t *testing.T) {
	redirectURI := "https://client.example.com/cb"
	mux, authSvc, client, aliceID := registerClientForAuthorize(t, "Sec", []string{redirectURI})
	grant, err := authSvc.IssueOAuthGrant(aliceID)
	if err != nil {
		t.Fatal(err)
	}

	wPut := httptest.NewRecorder()
	mux.ServeHTTP(wPut, httptest.NewRequest(http.MethodPut, oauth.AuthorizePath, nil))
	if wPut.Code != http.StatusMethodNotAllowed || wPut.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("PUT = %d Allow=%q", wPut.Code, wPut.Header().Get("Allow"))
	}

	for _, tc := range []struct{ cid, ruri string }{
		{"unknown", redirectURI}, {"", redirectURI}, {client.ClientID, ""}, {client.ClientID, "https://evil.example.com/cb"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+defaultAuthQuery(tc.cid, tc.ruri).Encode(), nil))
		if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Fatalf("open redirect GET (%q, %q) = %d Location=%q", tc.cid, tc.ruri, w.Code, w.Header().Get("Location"))
		}
	}

	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+defaultAuthQuery(client.ClientID, redirectURI).Encode(), nil))
	csrfCookie, csrfVal := extractCSRF(t, wGet)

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
			req := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader(f.Encode()))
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

	reqBig := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader("pad="+strings.Repeat("a", maxAuthorizeFormBytes)))
	reqBig.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wBig := httptest.NewRecorder()
	mux.ServeHTTP(wBig, reqBig)
	if wBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST = %d, want 413", wBig.Code)
	}

	for _, tc := range []struct {
		name      string
		mutate    func(url.Values)
		wantError string
	}{
		{"missing_response_type", func(v url.Values) { v.Del("response_type") }, "invalid_request"},
		{"unsupported_response_type", func(v url.Values) { v.Set("response_type", "token") }, "unsupported_response_type"},
		{"pkce_plain", func(v url.Values) { v.Set("code_challenge_method", "plain") }, "invalid_request"},
		{"pkce_short", func(v url.Values) { v.Set("code_challenge", "abc") }, "invalid_request"},
		{"resource_mismatch", func(v url.Values) { v.Set("resource", "https://other.example.com/mcp") }, "invalid_target"},
		{"scope_invalid", func(v url.Values) { v.Set("scope", "admin") }, "invalid_scope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := defaultAuthQuery(client.ClientID, redirectURI)
			tc.mutate(q)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+q.Encode(), nil))
			if w.Code != http.StatusFound {
				t.Fatalf("status = %d body=%s, want 302", w.Code, w.Body.String())
			}
			loc, _ := url.Parse(w.Header().Get("Location"))
			if loc.Query().Get("error") != tc.wantError || loc.Query().Get("state") != "xyz-123" || loc.Query().Get("iss") != testPublicOrigin {
				t.Fatalf("redirect = %s, want error=%s", loc.String(), tc.wantError)
			}
		})
	}

	nilMux := http.NewServeMux()
	oauth.RegisterAuthorizeRoute(nilMux, nil, oauth.NewClientResolver(authSvc), testPublicOrigin)
	wNilGet := httptest.NewRecorder()
	nilMux.ServeHTTP(wNilGet, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+defaultAuthQuery(client.ClientID, redirectURI).Encode(), nil))
	nilGetNonce := assertSecurityHeaders(t, wNilGet)
	nc, nv := extractCSRF(t, wNilGet)
	nf := defaultAuthQuery(client.ClientID, redirectURI)
	nf.Set("csrf_token", nv)
	nf.Set("grant_code", grant.Code)
	reqNil := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader(nf.Encode()))
	reqNil.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNil.AddCookie(nc)
	wNilPost := httptest.NewRecorder()
	nilMux.ServeHTTP(wNilPost, reqNil)
	if wNilPost.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil authSvc POST = %d, want 503", wNilPost.Code)
	}
	nilPostNonce := assertSecurityHeaders(t, wNilPost)
	if nilPostNonce == nilGetNonce {
		t.Fatalf("expected distinct nonce on 503 POST rerender, both were %q", nilPostNonce)
	}

	if _, err := authSvc.ConsumeOAuthGrant(grant.Code); err != nil {
		t.Fatalf("grant code should remain valid: %v", err)
	}
}

func TestAuthorizeHTTPOriginCookieNotSecure(t *testing.T) {
	redirectURI := "http://127.0.0.1:8080/cb"
	authSvc, _ := newTestAuthService(t)
	if _, err := authSvc.InitFirstAdmin("admin"); err != nil {
		t.Fatal(err)
	}
	client, err := authSvc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:   "CIMD Demo",
		RedirectURIs: []string{redirectURI},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	oauth.RegisterAuthorizeRoute(mux, authSvc, oauth.NewClientResolver(authSvc), "http://localhost:8080")

	q := defaultAuthQuery(client.ClientID, redirectURI)
	q.Set("resource", "http://localhost:8080/mcp")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+q.Encode(), nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "CIMD Demo") {
		t.Fatalf("authorize GET = %d body=%s", w.Code, w.Body.String())
	}
	c, _ := extractCSRF(t, w)
	if c.Secure {
		t.Fatal("expected Secure=false for plain http origin without TLS")
	}
}

func TestAuthorizeCSPAndLoopbackMatching(t *testing.T) {
	for _, tc := range []struct {
		name, redirectURI string
	}{
		{"https_origin", "https://client.example.com/cb"},
		{"http_loopback_ipv4", "http://127.0.0.1:8080/cb"},
		{"reverse_scheme", "com.example.app://callback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, _, client, _ := registerClientForAuthorize(t, "CSP", []string{tc.redirectURI})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+defaultAuthQuery(client.ClientID, tc.redirectURI).Encode(), nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET status = %d", w.Code)
			}
			assertSecurityHeaders(t, w)
		})
	}

	mux, _, client, _ := registerClientForAuthorize(t, "Loopback", []string{"http://127.0.0.1:8080/cb"})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+defaultAuthQuery(client.ClientID, "http://127.0.0.1:54321/cb").Encode(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("dynamic loopback port GET = %d body=%s", w.Code, w.Body.String())
	}
	assertSecurityHeaders(t, w)
}

func TestAuthorizeNonceUniquenessAndSubmitFeedbackMarkup(t *testing.T) {
	redirectURI := "https://client.example.com/cb"
	mux, _, client, _ := registerClientForAuthorize(t, "Feedback", []string{redirectURI})
	target := oauth.AuthorizePath + "?" + defaultAuthQuery(client.ClientID, redirectURI).Encode()

	w1 := httptest.NewRecorder()
	mux.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, target, nil))
	if w1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d", w1.Code)
	}
	nonce1 := assertSecurityHeaders(t, w1)

	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, target, nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("second GET status = %d", w2.Code)
	}
	nonce2 := assertSecurityHeaders(t, w2)
	if nonce1 == nonce2 {
		t.Fatalf("expected different nonces across requests, both were %q", nonce1)
	}

	body := w1.Body.String()
	for _, want := range []string{
		`<input type="hidden" id="action_input" value="">`,
		`<div id="pending" class="hint" aria-live="polite"></div>`,
		`button:disabled{opacity:.55;cursor:wait}`,
		`<button type="submit" name="action" value="approve">`,
		`<button type="submit" name="action" value="deny">`,
		`正在授权并跳转...`,
		`正在取消授权...`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("authorize page missing %q", want)
		}
	}
}

func TestAuthorizeApproveAdminUser(t *testing.T) {
	redirectURI := "https://client.example.com/cb"
	authSvc, _ := newTestAuthService(t)
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	client, err := authSvc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:   "Admin MCP",
		RedirectURIs: []string{redirectURI},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	oauth.RegisterAuthorizeRoute(mux, authSvc, oauth.NewClientResolver(authSvc), testPublicOrigin)

	grant, err := authSvc.IssueOAuthGrant(admin.ID)
	if err != nil {
		t.Fatalf("IssueOAuthGrant(admin): %v", err)
	}
	q := defaultAuthQuery(client.ClientID, redirectURI)
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, oauth.AuthorizePath+"?"+q.Encode(), nil))
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", wGet.Code, wGet.Body.String())
	}
	csrfCookie, csrfVal := extractCSRF(t, wGet)

	form := url.Values{}
	for k, v := range q {
		form[k] = v
	}
	form.Set("csrf_token", csrfVal)
	form.Set("grant_code", grant.Code)
	form.Set("action", "approve")
	reqPost := httptest.NewRequest(http.MethodPost, oauth.AuthorizePath, strings.NewReader(form.Encode()))
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPost.AddCookie(csrfCookie)
	wPost := httptest.NewRecorder()
	mux.ServeHTTP(wPost, reqPost)

	if wPost.Code != http.StatusFound {
		t.Fatalf("POST approve admin status = %d body=%s", wPost.Code, wPost.Body.String())
	}
	loc, err := url.Parse(wPost.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if got := loc.Query().Get("code"); len(got) != 64 {
		t.Fatalf("expected 64-char auth code for admin, got %q (loc=%s)", got, loc.String())
	}
}
