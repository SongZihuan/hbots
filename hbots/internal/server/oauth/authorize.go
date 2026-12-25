package oauth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

const (
	AuthorizePath         = "/oauth/authorize"
	csrfCookieName        = "hbots_oauth_csrf"
	maxAuthorizeBodyBytes = 16 << 10
	authorizeCSPBase      = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'"
)

type authorizeParams struct {
	ClientID, RedirectURI, ResponseType, CodeChallenge, CodeChallengeMethod, Resource, Scope, State string
}
type authorizePageData struct {
	authorizeParams
	ClientLabel, CSRFToken, Error string
}

var authorizeTmpl = template.Must(template.New("authorize").Parse(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>OAuth 授权</title>
<style>body{font-family:system-ui,-apple-system,sans-serif;max-width:440px;margin:48px auto;padding:0 16px;color:#111}h1{font-size:20px;margin:0 0 12px}.meta{background:#f5f5f5;padding:12px;border-radius:6px;margin:12px 0;word-break:break-all;font-size:14px}.err{color:#b00020;margin:12px 0;font-size:14px}label{display:block;margin:12px 0 6px;font-size:14px}input[type=text]{width:100%;box-sizing:border-box;padding:8px}.actions{margin-top:16px;display:flex;gap:8px}button{padding:8px 16px;cursor:pointer}</style>
</head><body><h1>授权应用访问 MCP</h1>
<div class="meta"><div><strong>应用：</strong>{{.ClientLabel}}</div><div><strong>Client ID：</strong>{{.ClientID}}</div><div><strong>权限范围：</strong>{{.Scope}}（访问 MCP 工具与查询接口）</div></div>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<form method="post" action="/oauth/authorize">
<input type="hidden" name="client_id" value="{{.ClientID}}"><input type="hidden" name="redirect_uri" value="{{.RedirectURI}}"><input type="hidden" name="response_type" value="{{.ResponseType}}"><input type="hidden" name="code_challenge" value="{{.CodeChallenge}}"><input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}"><input type="hidden" name="resource" value="{{.Resource}}"><input type="hidden" name="scope" value="{{.Scope}}"><input type="hidden" name="state" value="{{.State}}"><input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
<label for="grant_code">一次性授权码（管理员运行 <code>hbots server oauth grant &lt;user&gt;</code> 签发）：</label><input id="grant_code" name="grant_code" type="text" autocomplete="off">
<div class="actions"><button type="submit" name="action" value="approve">确认授权</button><button type="submit" name="action" value="deny">拒绝</button></div>
</form></body></html>`))

// RegisterAuthorizeRoute mounts GET and POST /oauth/authorize on mux.
func RegisterAuthorizeRoute(mux *http.ServeMux, store *ClientStore, grants *GrantManager, publicURL string) {
	mux.HandleFunc(AuthorizePath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodGet:
			handleAuthorizeGet(w, r, store, publicURL)
		case http.MethodPost:
			handleAuthorizePost(w, r, store, grants, publicURL)
		default:
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		}
	})
}

func isHTTPS(r *http.Request, origin string) bool {
	return r.TLS != nil || strings.HasPrefix(strings.ToLower(origin), "https://")
}

func handleAuthorizeGet(w http.ResponseWriter, r *http.Request, store *ClientStore, publicURL string) {
	origin := RequestOrigin(r, publicURL)
	client, p, ok := validateAuthorizeRequest(w, r, store, r.URL.Query(), origin)
	if !ok {
		return
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		http.Error(w, "生成安全令牌失败", http.StatusInternalServerError)
		return
	}
	csrf := hex.EncodeToString(buf)
	http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: csrf, Path: AuthorizePath, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r, origin)})
	renderAuthorizePage(w, http.StatusOK, client, p, csrf, "")
}

func handleAuthorizePost(w http.ResponseWriter, r *http.Request, store *ClientStore, grants *GrantManager, publicURL string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthorizeBodyBytes)
	if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "请求体超过大小限制", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	cookie, err := r.Cookie(csrfCookieName)
	csrf := r.PostForm.Get("csrf_token")
	if err != nil || cookie.Value == "" || csrf == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(csrf)) != 1 {
		http.Error(w, "CSRF 校验失败", http.StatusForbidden)
		return
	}
	origin := RequestOrigin(r, publicURL)
	client, p, ok := validateAuthorizeRequest(w, r, store, r.PostForm, origin)
	if !ok {
		return
	}
	if r.PostForm.Get("action") == "deny" {
		clearCSRFCookie(w, isHTTPS(r, origin))
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "access_denied")
		return
	}
	if grants == nil {
		renderAuthorizePage(w, http.StatusServiceUnavailable, client, p, csrf, ErrGrantNotReady.Error())
		return
	}
	grant, err := grants.Consume(r.PostForm.Get("grant_code"))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrGrantNotReady) {
			status = http.StatusServiceUnavailable
		}
		renderAuthorizePage(w, status, client, p, csrf, err.Error())
		return
	}
	code, err := store.IssueAuthCode(AuthCode{ClientID: client.ClientID, UserID: grant.UserID, RedirectURI: p.RedirectURI, CodeChallenge: p.CodeChallenge, CodeChallengeMethod: p.CodeChallengeMethod, Resource: p.Resource, Scope: p.Scope})
	if err != nil {
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "server_error")
		return
	}
	clearCSRFCookie(w, isHTTPS(r, origin))
	redirectOAuth(w, r, p.RedirectURI, p.State, origin, "code", code)
}

func validateAuthorizeRequest(w http.ResponseWriter, r *http.Request, store *ClientStore, vals url.Values, origin string) (Client, authorizeParams, bool) {
	p := authorizeParams{vals.Get("client_id"), vals.Get("redirect_uri"), vals.Get("response_type"), vals.Get("code_challenge"), vals.Get("code_challenge_method"), vals.Get("resource"), vals.Get("scope"), vals.Get("state")}
	if store == nil || p.ClientID == "" || p.RedirectURI == "" {
		http.Error(w, "缺少 client_id 或 redirect_uri", http.StatusBadRequest)
		return Client{}, authorizeParams{}, false
	}
	client, err := store.ResolveClient(r.Context(), p.ClientID)
	if err != nil {
		http.Error(w, "无效的 client_id", http.StatusBadRequest)
		return Client{}, authorizeParams{}, false
	}
	if ValidateRedirectURI(p.RedirectURI) != nil || !matchRedirectURI(client.RedirectURIs, p.RedirectURI) {
		http.Error(w, "redirect_uri 与客户端登记不匹配", http.StatusBadRequest)
		return Client{}, authorizeParams{}, false
	}
	switch {
	case p.ResponseType == "":
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_request")
		return Client{}, authorizeParams{}, false
	case p.ResponseType != "code":
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "unsupported_response_type")
		return Client{}, authorizeParams{}, false
	case p.CodeChallengeMethod != "S256" || !isValidCodeChallenge(p.CodeChallenge):
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_request")
		return Client{}, authorizeParams{}, false
	case p.Resource != "" && p.Resource != origin+"/mcp":
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_target")
		return Client{}, authorizeParams{}, false
	case p.Scope == "":
		p.Scope = "mcp"
	case !slices.Contains(strings.Fields(p.Scope), "mcp"):
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_scope")
		return Client{}, authorizeParams{}, false
	default:
		p.Scope = "mcp"
	}
	return client, p, true
}

func isValidCodeChallenge(s string) bool {
	if len(s) != 43 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < 'A' || b > 'Z') && (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func redirectOAuth(w http.ResponseWriter, r *http.Request, redirectURI, state, origin, key, val string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "无效的 redirect_uri", http.StatusBadRequest)
		return
	}
	q := u.Query()
	q.Set(key, val)
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", origin)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func clearCSRFCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: "", Path: AuthorizePath, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure})
}

func renderAuthorizePage(w http.ResponseWriter, status int, c Client, p authorizeParams, csrf, errMsg string) {
	label := c.ClientName
	if label == "" {
		label = c.ClientID
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", buildAuthorizeCSP(p.RedirectURI))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	_ = authorizeTmpl.Execute(w, authorizePageData{authorizeParams: p, ClientLabel: label, CSRFToken: csrf, Error: errMsg})
}

func matchRedirectURI(registeredURIs []string, requested string) bool {
	if slices.Contains(registeredURIs, requested) {
		return true
	}
	if strings.Contains(requested, "#") {
		return false
	}
	reqU, err := url.Parse(requested)
	if err != nil || !isLoopbackHTTPRedirect(reqU) {
		return false
	}
	for _, reg := range registeredURIs {
		if strings.Contains(reg, "#") {
			continue
		}
		regU, err := url.Parse(reg)
		if err != nil || !isLoopbackHTTPRedirect(regU) {
			continue
		}
		if regU.Scheme == reqU.Scheme && regU.Hostname() == reqU.Hostname() &&
			regU.Path == reqU.Path && regU.RawPath == reqU.RawPath &&
			regU.RawQuery == reqU.RawQuery && regU.ForceQuery == reqU.ForceQuery {
			return true
		}
	}
	return false
}

func isLoopbackHTTPRedirect(u *url.URL) bool {
	if u == nil || strings.ToLower(u.Scheme) != "http" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" && !isValidPort(port) {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

func isValidPort(port string) bool {
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	n := 0
	for i := range len(port) {
		b := port[i]
		if b < '0' || b > '9' {
			return false
		}
		n = n*10 + int(b-'0')
	}
	return n >= 1 && n <= 65535
}

func buildAuthorizeCSP(redirectURI string) string {
	if src, ok := cspFormActionSource(redirectURI); ok {
		return authorizeCSPBase + " " + src
	}
	return authorizeCSPBase
}

func cspFormActionSource(redirectURI string) (string, bool) {
	if redirectURI == "" || ValidateRedirectURI(redirectURI) != nil {
		return "", false
	}
	if strings.ContainsAny(redirectURI, ";'\",") || strings.ContainsFunc(redirectURI, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return "", false
	}
	u, err := url.Parse(redirectURI)
	if err != nil || u.Scheme == "" || u.Opaque != "" || u.User != nil {
		return "", false
	}
	switch scheme := strings.ToLower(u.Scheme); scheme {
	case "https":
		if u.Host == "" || strings.HasSuffix(u.Host, ":") {
			return "", false
		}
		port := u.Port()
		if port != "" && !isValidPort(port) {
			return "", false
		}
		formattedHost, ok := formatValidCSPHost(strings.ToLower(u.Hostname()))
		if !ok {
			return "", false
		}
		if port != "" {
			return "https://" + formattedHost + ":" + port, true
		}
		return "https://" + formattedHost, true
	case "http":
		if u.Host == "" || strings.HasSuffix(u.Host, ":") {
			return "", false
		}
		if port := u.Port(); port != "" && !isValidPort(port) {
			return "", false
		}
		switch strings.ToLower(u.Hostname()) {
		case "127.0.0.1":
			return "http://127.0.0.1:*", true
		case "localhost":
			return "http://localhost:*", true
		case "::1":
			return "http://[::1]:*", true
		default:
			return "", false
		}
	default:
		if !reverseSchemeRE.MatchString(scheme) || (u.Host == "" && u.Path == "") {
			return "", false
		}
		return scheme + ":", true
	}
}

func formatValidCSPHost(host string) (string, bool) {
	if host == "" {
		return "", false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", false
		}
		if ip.Is6() {
			for i := range len(host) {
				b := host[i]
				if (b < '0' || b > '9') && (b < 'a' || b > 'f') && b != ':' && b != '.' {
					return "", false
				}
			}
			return "[" + host + "]", true
		}
		for i := range len(host) {
			b := host[i]
			if (b < '0' || b > '9') && b != '.' {
				return "", false
			}
		}
		return host, true
	}
	if !isValidCSPHostname(host) {
		return "", false
	}
	return host, true
}

func isValidCSPHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			b := label[i]
			if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' {
				return false
			}
		}
	}
	return true
}
