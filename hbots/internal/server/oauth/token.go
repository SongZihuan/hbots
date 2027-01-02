package oauth

import (
	"errors"
	"mime"
	"net/http"

	"github.com/SongZihuan/hbots/auth"
)

const (
	// TokenPath 是 RFC 6749 OAuth 2.1 令牌端点路径。
	TokenPath = "/oauth/token"
	// RevokePath 是 RFC 7009 OAuth 令牌吊销端点路径。
	RevokePath = "/oauth/revoke"
	// maxTokenBodyBytes 限制令牌签发与吊销表单请求体大小上限。
	maxTokenBodyBytes = 16 << 10
)

// TokenResponse 是 [auth.OAuthTokenResponse] 的别名。
type TokenResponse = auth.OAuthTokenResponse

// setNoCacheHeaders 为令牌响应设置禁止缓存的 HTTP 响应头。
func setNoCacheHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

// parseOAuthForm 校验表单 Content-Type 并按大小上限解析 URL 编码表单。
func parseOAuthForm(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "Content-Type 必须为 application/x-www-form-urlencoded")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenBodyBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "请求表单无效或超过 16 KiB 上限")
		return false
	}
	return true
}

// RegisterTokenRoute 在 mux 上挂载 POST /oauth/token 路由。
func RegisterTokenRoute(mux *http.ServeMux, authSvc *auth.Service, publicURL string) {
	mux.HandleFunc(TokenPath, func(w http.ResponseWriter, r *http.Request) {
		setNoCacheHeaders(w)
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if !parseOAuthForm(w, r) {
			return
		}
		if authSvc == nil {
			writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "服务端尚未就绪")
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			handleAuthorizationCodeGrant(w, r, authSvc, publicURL)
		case "refresh_token":
			handleRefreshTokenGrant(w, r, authSvc, publicURL)
		default:
			writeOAuthErr(w, http.StatusBadRequest, "unsupported_grant_type", "不支持的 grant_type")
		}
	})
}

// handleAuthorizationCodeGrant 处理 authorization_code 模式的令牌兑换请求。
func handleAuthorizationCodeGrant(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, publicURL string) {
	code := r.PostForm.Get("code")
	clientID := r.PostForm.Get("client_id")
	redirectURI := r.PostForm.Get("redirect_uri")
	verifier := r.PostForm.Get("code_verifier")
	if code == "" || clientID == "" || redirectURI == "" || verifier == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "缺少必要的 authorization_code 参数")
		return
	}
	origin := RequestOrigin(r, publicURL)
	if origin == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "无法确定请求来源")
		return
	}
	resp, err := authSvc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
		Code:              code,
		ClientID:          clientID,
		RedirectURI:       redirectURI,
		CodeVerifier:      verifier,
		RequestedResource: r.PostForm.Get("resource"),
		ExpectedResource:  origin + "/mcp",
	})
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrOAuthInvalidTarget):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_target", "resource 与预期资源不匹配")
		case errors.Is(err, auth.ErrOAuthInvalidGrant), errors.Is(err, auth.ErrOAuthInvalidAuthCode):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "授权码无效或已过期")
		default:
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "签发令牌失败")
		}
		return
	}
	writeJSONStatus(w, http.StatusOK, resp)
}

// handleRefreshTokenGrant 处理 refresh_token 模式的令牌轮换请求。
func handleRefreshTokenGrant(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, publicURL string) {
	refreshToken := r.PostForm.Get("refresh_token")
	if refreshToken == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "缺少 refresh_token")
		return
	}
	origin := RequestOrigin(r, publicURL)
	if origin == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "无法确定请求来源")
		return
	}
	resp, err := authSvc.RotateOAuthRefreshToken(auth.OAuthRefreshRequest{
		RefreshToken:      refreshToken,
		ClientID:          r.PostForm.Get("client_id"),
		HasClientID:       r.PostForm.Has("client_id"),
		RequestedResource: r.PostForm.Get("resource"),
		ExpectedResource:  origin + "/mcp",
		PublicURL:         publicURL,
	})
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrOAuthInvalidTarget):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_target", "resource 与令牌绑定不匹配")
		case errors.Is(err, auth.ErrOAuthInvalidGrant):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "refresh_token 无效、已过期或已被重用")
		default:
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "刷新令牌失败")
		}
		return
	}
	writeJSONStatus(w, http.StatusOK, resp)
}

// RegisterRevokeRoute 在 mux 上挂载 RFC 7009 的 POST /oauth/revoke 路由。
func RegisterRevokeRoute(mux *http.ServeMux, authSvc *auth.Service) {
	mux.HandleFunc(RevokePath, func(w http.ResponseWriter, r *http.Request) {
		setNoCacheHeaders(w)
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if !parseOAuthForm(w, r) {
			return
		}
		if authSvc == nil {
			writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "服务端尚未就绪")
			return
		}
		token := r.PostForm.Get("token")
		if token == "" {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "缺少 token")
			return
		}
		if err := authSvc.RevokeOAuthToken(token, r.PostForm.Get("token_type_hint")); err != nil {
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "吊销令牌失败")
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
