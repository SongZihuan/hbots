package oauth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/SongZihuan/hbots/auth"
)

// 授权端点路径、CSRF Cookie 名称与请求体上限常量。
const (
	AuthorizePath         = "/oauth/authorize"
	csrfCookieName        = "hbots_oauth_csrf"
	maxAuthorizeBodyBytes = 16 << 10
)

// authorizeParams 保存 OAuth 2.1 授权请求的查询/表单参数。
type authorizeParams struct {
	ClientID, RedirectURI, ResponseType, CodeChallenge, CodeChallengeMethod, Resource, Scope, State string
}

// authorizePageData 保存渲染授权确认 HTML 页面所需的模板数据。
type authorizePageData struct {
	authorizeParams
	ClientLabel, CSRFToken, Error, ScriptNonce string
}

// authorizeTmpl 是带 CSP nonce 防重提交脚本的 OAuth 授权确认页模板。
var authorizeTmpl = template.Must(template.New("authorize").Parse(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>OAuth 授权</title>
<style>body{font-family:system-ui,-apple-system,sans-serif;max-width:440px;margin:48px auto;padding:0 16px;color:#111}h1{font-size:20px;margin:0 0 12px}.meta{background:#f5f5f5;padding:12px;border-radius:6px;margin:12px 0;word-break:break-all;font-size:14px}.err{color:#b00020;margin:12px 0;font-size:14px}label{display:block;margin:12px 0 6px;font-size:14px}input[type=text]{width:100%;box-sizing:border-box;padding:8px}.actions{margin-top:16px;display:flex;gap:8px}button{padding:8px 16px;cursor:pointer}button:disabled{opacity:.55;cursor:wait}.hint{margin-top:12px;font-size:14px;color:#555;min-height:1.2em}</style>
</head><body><h1>授权应用访问 MCP</h1>
<div class="meta"><div><strong>应用：</strong>{{.ClientLabel}}</div><div><strong>Client ID：</strong>{{.ClientID}}</div><div><strong>权限范围：</strong>{{.Scope}}（访问 MCP 工具与查询接口）</div></div>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<form id="auth_form" method="post" action="/oauth/authorize">
<input type="hidden" name="client_id" value="{{.ClientID}}"><input type="hidden" name="redirect_uri" value="{{.RedirectURI}}"><input type="hidden" name="response_type" value="{{.ResponseType}}"><input type="hidden" name="code_challenge" value="{{.CodeChallenge}}"><input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}"><input type="hidden" name="resource" value="{{.Resource}}"><input type="hidden" name="scope" value="{{.Scope}}"><input type="hidden" name="state" value="{{.State}}"><input type="hidden" name="csrf_token" value="{{.CSRFToken}}"><input type="hidden" id="action_input" value="">
<label for="grant_code">一次性授权码（管理员运行 <code>hbots ops auth oauth grant &lt;user&gt;</code> 签发）：</label><input id="grant_code" name="grant_code" type="text" autocomplete="off">
<div class="actions"><button type="submit" name="action" value="approve">确认授权</button><button type="submit" name="action" value="deny">拒绝</button></div>
<div id="pending" class="hint" aria-live="polite"></div>
</form>
<script nonce="{{.ScriptNonce}}">(function(){var f=document.getElementById("auth_form"),a=document.getElementById("action_input"),p=document.getElementById("pending");if(!f||!a||!p)return;var btns=f.querySelectorAll('button[type="submit"]'),submitted=false,clicked="";Array.prototype.forEach.call(btns,function(b){b.addEventListener("click",function(){if(!submitted)clicked=b.value||"";});});f.addEventListener("submit",function(e){if(submitted){e.preventDefault();return;}submitted=true;var act=(e.submitter&&e.submitter.value)||clicked||"approve";a.value=act;a.name="action";Array.prototype.forEach.call(btns,function(b){b.removeAttribute("name");b.disabled=true;});p.textContent=act==="deny"?"正在取消授权...":"正在授权并跳转...";});})();</script>
</body></html>`))

// RegisterAuthorizeRoute 在 mux 上挂载 GET 与 POST /oauth/authorize 路由。
func RegisterAuthorizeRoute(mux *http.ServeMux, authSvc *auth.Service, resolver *ClientResolver, publicURL string) {
	if resolver == nil {
		resolver = NewClientResolver(authSvc)
	}
	mux.HandleFunc(AuthorizePath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodGet:
			handleAuthorizeGet(w, r, resolver, publicURL)
		case http.MethodPost:
			handleAuthorizePost(w, r, authSvc, resolver, publicURL)
		default:
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		}
	})
}

// isHTTPS 报告当前请求或推导来源是否采用 HTTPS。
func isHTTPS(r *http.Request, origin string) bool {
	return r.TLS != nil || strings.HasPrefix(strings.ToLower(origin), "https://")
}

// handleAuthorizeGet 校验授权参数、写入 CSRF Cookie 并渲染授权确认页。
func handleAuthorizeGet(w http.ResponseWriter, r *http.Request, resolver *ClientResolver, publicURL string) {
	origin := RequestOrigin(r, publicURL)
	client, p, ok := validateAuthorizeRequest(w, r, resolver, r.URL.Query(), origin)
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

// handleAuthorizePost 校验 CSRF 与一次性授权码后签发授权码并重定向回客户端。
func handleAuthorizePost(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, resolver *ClientResolver, publicURL string) {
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
	client, p, ok := validateAuthorizeRequest(w, r, resolver, r.PostForm, origin)
	if !ok {
		return
	}
	if r.PostForm.Get("action") == "deny" {
		clearCSRFCookie(w, isHTTPS(r, origin))
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "access_denied")
		return
	}
	if authSvc == nil {
		renderAuthorizePage(w, http.StatusServiceUnavailable, client, p, csrf, "服务端尚未就绪，请稍后重试")
		return
	}
	user, err := authSvc.ConsumeOAuthGrant(r.PostForm.Get("grant_code"))
	if err != nil {
		status := http.StatusBadRequest
		msg := err.Error()
		if !errors.Is(err, auth.ErrOAuthInvalidGrantCode) {
			status = http.StatusInternalServerError
			msg = "校验授权码失败"
		}
		renderAuthorizePage(w, status, client, p, csrf, msg)
		return
	}
	code, err := authSvc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            client.ClientID,
		UserID:              user.ID,
		RedirectURI:         p.RedirectURI,
		CodeChallenge:       p.CodeChallenge,
		CodeChallengeMethod: p.CodeChallengeMethod,
		Resource:            p.Resource,
		Scope:               p.Scope,
	})
	if err != nil {
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "server_error")
		return
	}
	clearCSRFCookie(w, isHTTPS(r, origin))
	redirectOAuth(w, r, p.RedirectURI, p.State, origin, "code", code)
}

// validateAuthorizeRequest 解析并核验 client_id、redirect_uri、PKCE、resource 与 scope 参数。
func validateAuthorizeRequest(w http.ResponseWriter, r *http.Request, resolver *ClientResolver, vals url.Values, origin string) (auth.OAuthClient, authorizeParams, bool) {
	p := authorizeParams{
		ClientID:            vals.Get("client_id"),
		RedirectURI:         vals.Get("redirect_uri"),
		ResponseType:        vals.Get("response_type"),
		CodeChallenge:       vals.Get("code_challenge"),
		CodeChallengeMethod: vals.Get("code_challenge_method"),
		Resource:            vals.Get("resource"),
		Scope:               vals.Get("scope"),
		State:               vals.Get("state"),
	}
	if resolver == nil || p.ClientID == "" || p.RedirectURI == "" {
		http.Error(w, "缺少 client_id 或 redirect_uri", http.StatusBadRequest)
		return auth.OAuthClient{}, authorizeParams{}, false
	}
	client, err := resolver.Resolve(r.Context(), p.ClientID)
	if err != nil {
		http.Error(w, "无效的 client_id", http.StatusBadRequest)
		return auth.OAuthClient{}, authorizeParams{}, false
	}
	if auth.ValidateOAuthRedirectURI(p.RedirectURI) != nil || !auth.MatchOAuthRedirectURI(client.RedirectURIs, p.RedirectURI) {
		http.Error(w, "redirect_uri 与客户端登记不匹配", http.StatusBadRequest)
		return auth.OAuthClient{}, authorizeParams{}, false
	}
	switch {
	case p.ResponseType == "":
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_request")
		return auth.OAuthClient{}, authorizeParams{}, false
	case p.ResponseType != "code":
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "unsupported_response_type")
		return auth.OAuthClient{}, authorizeParams{}, false
	case p.CodeChallengeMethod != "S256" || !auth.IsValidOAuthCodeChallenge(p.CodeChallenge):
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_request")
		return auth.OAuthClient{}, authorizeParams{}, false
	case p.Resource != "" && p.Resource != origin+"/mcp":
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_target")
		return auth.OAuthClient{}, authorizeParams{}, false
	case p.Scope == "":
		p.Scope = "mcp"
	case !slices.Contains(strings.Fields(p.Scope), "mcp"):
		redirectOAuth(w, r, p.RedirectURI, p.State, origin, "error", "invalid_scope")
		return auth.OAuthClient{}, authorizeParams{}, false
	default:
		p.Scope = "mcp"
	}
	return client, p, true
}

// redirectOAuth 附加结果参数、state 与 iss 后 302 重定向回客户端 redirect_uri。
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

// clearCSRFCookie 清除授权表单使用的 CSRF Cookie。
func clearCSRFCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: "", Path: AuthorizePath, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure})
}

// renderAuthorizePage 生成随机 CSP nonce 并渲染 OAuth 授权确认页面。
func renderAuthorizePage(w http.ResponseWriter, status int, c auth.OAuthClient, p authorizeParams, csrf, errMsg string) {
	nonceBuf := make([]byte, 16)
	if _, err := rand.Read(nonceBuf); err != nil {
		http.Error(w, "生成安全随机数失败", http.StatusInternalServerError)
		return
	}
	nonce := hex.EncodeToString(nonceBuf)
	csp := "default-src 'none'; style-src 'unsafe-inline'; script-src 'nonce-" + nonce + "'; frame-ancestors 'none'"

	label := c.ClientName
	if label == "" {
		label = c.ClientID
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	_ = authorizeTmpl.Execute(w, authorizePageData{authorizeParams: p, ClientLabel: label, CSRFToken: csrf, Error: errMsg, ScriptNonce: nonce})
}
