package service

import (
	"crypto/sha256"
	"errors"
	"time"
)

const (
	// DefaultOAuthGrantTTL is the lifetime of in-memory one-time OAuth grant codes.
	DefaultOAuthGrantTTL = 10 * time.Minute
	// DefaultOAuthAuthCodeTTL is the lifetime of issued OAuth authorization codes.
	DefaultOAuthAuthCodeTTL = 5 * time.Minute
	// DefaultOAuthAccessTokenTTL is the lifetime of issued OAuth access tokens.
	DefaultOAuthAccessTokenTTL = time.Hour
	// DefaultOAuthRefreshTokenTTL is the lifetime of issued OAuth refresh tokens.
	DefaultOAuthRefreshTokenTTL = 30 * 24 * time.Hour

	maxRegisteredOAuthClients = 1024
	maxOAuthGrants            = 64
	authCodeReplaySentinel    = "replay:revoked"
)

var (
	ErrOAuthClientNotFound        = errors.New("oauth client not found")
	ErrOAuthInvalidRedirectURI    = errors.New("oauth invalid redirect uri")
	ErrOAuthInvalidClientMetadata = errors.New("oauth invalid client metadata")
	ErrOAuthInvalidAuthCode       = errors.New("oauth auth code invalid or expired")
	ErrOAuthInvalidGrant          = errors.New("oauth invalid grant")
	ErrOAuthInvalidTarget         = errors.New("oauth invalid target")
	ErrOAuthInvalidToken          = errors.New("oauth invalid token")
	ErrOAuthUserRequired          = errors.New("必须指定目标用户")
	ErrOAuthUserNotFound          = errors.New("未找到指定用户")
	ErrOAuthUserAmbiguous         = errors.New("存在多个同名用户，请使用用户 ID 指定")
	ErrOAuthUserUnavailable       = errors.New("目标用户状态非活跃，无法签发授权码")
	ErrOAuthAdminForbidden        = errors.New("不允许为管理员签发 OAuth 授权码")
	ErrOAuthInvalidGrantCode      = errors.New("一次性授权码无效或已过期")
)

// OAuthClient represents a dynamically registered or CIMD-resolved public OAuth client.
type OAuthClient struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
}

// OAuthGrant is the response returned when issuing a one-time OAuth grant code.
type OAuthGrant struct {
	Code      string    `json:"code"`
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	ExpiresAt time.Time `json:"expires_at"`
}

// OAuthAuthCode stores metadata associated with a short-lived OAuth authorization code.
type OAuthAuthCode struct {
	ClientID            string
	UserID              string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
	Scope               string
	ExpiresAt           time.Time
}

// OAuthCodeExchangeRequest contains validated parameters for exchanging an authorization code.
type OAuthCodeExchangeRequest struct {
	Code              string
	ClientID          string
	RedirectURI       string
	CodeVerifier      string
	RequestedResource string
	ExpectedResource  string
}

// OAuthRefreshRequest contains validated parameters for rotating a refresh token.
type OAuthRefreshRequest struct {
	RefreshToken      string
	ClientID          string
	HasClientID       bool
	RequestedResource string
	ExpectedResource  string
	PublicURL         string
}

// OAuthTokenResponse is the RFC 6749 token payload returned after code exchange or refresh.
type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// OAuthSessionInfo describes an active OAuth token family bound to a user.
type OAuthSessionInfo struct {
	FamilyID  string    `json:"family_id"`
	ClientID  string    `json:"client_id"`
	UserID    string    `json:"user_id"`
	Resource  string    `json:"resource"`
	Scope     string    `json:"scope"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type oauthGrantEntry struct {
	hash      [sha256.Size]byte
	expiresAt time.Time
	userID    string
	username  string
}
