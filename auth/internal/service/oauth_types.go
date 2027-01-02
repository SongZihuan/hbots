package service

import (
	"crypto/sha256"
	"errors"
	"time"
)

// OAuth 2.1 默认有效期与内存容量限制常量。
const (
	// DefaultOAuthGrantTTL 是内存中一次性 OAuth 授权码的有效期。
	DefaultOAuthGrantTTL = 10 * time.Minute
	// DefaultOAuthAuthCodeTTL 是已签发 OAuth 授权码的有效期。
	DefaultOAuthAuthCodeTTL = 5 * time.Minute
	// DefaultOAuthAccessTokenTTL 是已签发 OAuth 访问令牌的有效期。
	DefaultOAuthAccessTokenTTL = time.Hour
	// DefaultOAuthRefreshTokenTTL 是已签发 OAuth 刷新令牌的有效期。
	DefaultOAuthRefreshTokenTTL = 30 * 24 * time.Hour

	maxRegisteredOAuthClients = 1024
	maxOAuthGrants            = 64
	authCodeReplaySentinel    = "replay:revoked"
)

// OAuth 2.1 流程中的哨兵错误定义。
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
	ErrOAuthInvalidGrantCode      = errors.New("一次性授权码无效或已过期")
)

// OAuthClient 表示动态注册或经 CIMD 解析得到的公共 OAuth 客户端。
type OAuthClient struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
}

// OAuthGrant 表示签发一次性 OAuth 授权码时的返回载荷。
type OAuthGrant struct {
	Code      string    `json:"code"`
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	ExpiresAt time.Time `json:"expires_at"`
}

// OAuthAuthCode 保存短期 OAuth 授权码关联的元数据。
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

// OAuthCodeExchangeRequest 包含使用授权码换取令牌所需的已校验参数。
type OAuthCodeExchangeRequest struct {
	Code              string
	ClientID          string
	RedirectURI       string
	CodeVerifier      string
	RequestedResource string
	ExpectedResource  string
}

// OAuthRefreshRequest 包含轮换刷新令牌所需的已校验参数。
type OAuthRefreshRequest struct {
	RefreshToken      string
	ClientID          string
	HasClientID       bool
	RequestedResource string
	ExpectedResource  string
	PublicURL         string
}

// OAuthTokenResponse 是授权码换取或令牌刷新后返回的 RFC 6749 载荷。
type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// OAuthSessionInfo 描述绑定到某个用户的活跃 OAuth 令牌族。
type OAuthSessionInfo struct {
	FamilyID  string    `json:"family_id"`
	ClientID  string    `json:"client_id"`
	UserID    string    `json:"user_id"`
	Resource  string    `json:"resource"`
	Scope     string    `json:"scope"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// oauthGrantEntry 保存内存中一次性授权码的摘要、过期时间与目标用户。
type oauthGrantEntry struct {
	hash      [sha256.Size]byte
	expiresAt time.Time
	userID    string
	username  string
}
