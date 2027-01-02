package auth

import (
	"github.com/SongZihuan/hbots/auth/internal/plugin"
	"github.com/SongZihuan/hbots/auth/internal/service"
	"github.com/SongZihuan/hbots/contract"
)

// Service 表示身份认证服务。
type Service = service.Service

// Config 配置身份认证服务。
type Config = service.Config

// Identity 表示返回给 BotGate 插件的已验明身份快照。
type Identity = plugin.Identity

// 请求上下文、签名票据与用户类型转发，用于绑定请求的内部票据。
type (
	User           = service.User
	RequestContext = service.RequestContext
	SignedContext  = service.SignedContext
)

// 签名票据前缀、网关签发方与请求人签名身份常量转发。
const (
	SignedContextPrefix = service.SignedContextPrefix
	IssuerGateway       = service.IssuerGateway
	CapacityRequester   = service.CapacityRequester
)

// ErrUnauthorized 表示凭据无效或未被接受。
var ErrUnauthorized = service.ErrUnauthorized

// IsSignedContext 报告 token 是否带有内部 hbsc1: 前缀。
func IsSignedContext(token string) bool { return service.IsSignedContext(token) }

// EncodeSignedContext 将 [SignedContext] 编码为 hbsc1:<base64url> 字符串。
func EncodeSignedContext(s SignedContext) (string, error) { return service.EncodeSignedContext(s) }

// DecodeSignedContext 将 hbsc1:<base64url> 字符串解析为 [SignedContext]。
func DecodeSignedContext(tok string) (SignedContext, error) { return service.DecodeSignedContext(tok) }

// CanonicalInputParams 规范化流水线输入参数，避免浮点往返损失整数精度。
func CanonicalInputParams(in map[string]any) (map[string]string, error) {
	return service.CanonicalInputParams(in)
}

// OAuth 领域类型转发。
type (
	OAuthClient              = service.OAuthClient
	OAuthGrant               = service.OAuthGrant
	OAuthAuthCode            = service.OAuthAuthCode
	OAuthCodeExchangeRequest = service.OAuthCodeExchangeRequest
	OAuthRefreshRequest      = service.OAuthRefreshRequest
	OAuthTokenResponse       = service.OAuthTokenResponse
	OAuthSessionInfo         = service.OAuthSessionInfo
)

// OAuth 默认有效期常量转发。
const (
	DefaultOAuthGrantTTL        = service.DefaultOAuthGrantTTL
	DefaultOAuthAuthCodeTTL     = service.DefaultOAuthAuthCodeTTL
	DefaultOAuthAccessTokenTTL  = service.DefaultOAuthAccessTokenTTL
	DefaultOAuthRefreshTokenTTL = service.DefaultOAuthRefreshTokenTTL
)

// OAuth 哨兵错误转发。
var (
	ErrOAuthClientNotFound        = service.ErrOAuthClientNotFound
	ErrOAuthInvalidRedirectURI    = service.ErrOAuthInvalidRedirectURI
	ErrOAuthInvalidClientMetadata = service.ErrOAuthInvalidClientMetadata
	ErrOAuthInvalidAuthCode       = service.ErrOAuthInvalidAuthCode
	ErrOAuthInvalidGrant          = service.ErrOAuthInvalidGrant
	ErrOAuthInvalidTarget         = service.ErrOAuthInvalidTarget
	ErrOAuthInvalidToken          = service.ErrOAuthInvalidToken
	ErrOAuthUserRequired          = service.ErrOAuthUserRequired
	ErrOAuthUserNotFound          = service.ErrOAuthUserNotFound
	ErrOAuthUserAmbiguous         = service.ErrOAuthUserAmbiguous
	ErrOAuthUserUnavailable       = service.ErrOAuthUserUnavailable
	ErrOAuthInvalidGrantCode      = service.ErrOAuthInvalidGrantCode
)

// ValidateOAuthRedirectURIs 校验非空的 OAuth 重定向 URI 列表。
func ValidateOAuthRedirectURIs(uris []string) error {
	return service.ValidateOAuthRedirectURIs(uris)
}

// ValidateOAuthRedirectURI 校验单个 OAuth 2.1 重定向 URI。
func ValidateOAuthRedirectURI(raw string) error {
	return service.ValidateOAuthRedirectURI(raw)
}

// MatchOAuthRedirectURI 判定请求的重定向 URI 是否与已注册列表匹配（含 RFC 8252 回环动态端口）。
func MatchOAuthRedirectURI(registeredURIs []string, requested string) bool {
	return service.MatchOAuthRedirectURI(registeredURIs, requested)
}

// IsValidOAuthCodeChallenge 校验 43 位无填充 base64url 的 PKCE S256 质询串。
func IsValidOAuthCodeChallenge(s string) bool {
	return service.IsValidOAuthCodeChallenge(s)
}

// IsReverseDomainScheme 报告 scheme 是否符合反向域名自定义协议格式。
func IsReverseDomainScheme(scheme string) bool {
	return service.IsReverseDomainScheme(scheme)
}

// PluginOption 配置 [NewPlugin] 的可选行为。
type PluginOption func(*pluginOptions)

// pluginOptions 保存 [NewPlugin] 的可选配置项。
type pluginOptions struct {
	oauthEnabled   bool
	oauthPublicURL string
}

// WithOAuth 在执行面 auth 插件上启用 OAuth 2.1 访问令牌校验。
// Service.VerifyToken 本身仍严格限制为静态令牌。
func WithOAuth(publicURL string) PluginOption {
	return func(o *pluginOptions) {
		o.oauthEnabled = true
		o.oauthPublicURL = publicURL
	}
}

// NewService 根据 cfg 打开身份认证服务。
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin 通过 plugin.Provider 接口将 svc 适配为 [contract.Plugin]。
func NewPlugin(svc *Service, opts ...PluginOption) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	var o pluginOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return plugin.New(providerAdapter{
		svc:            svc,
		oauthEnabled:   o.oauthEnabled,
		oauthPublicURL: o.oauthPublicURL,
	})
}

// providerAdapter 将 *service.Service 适配为 plugin 包所需的接口。
type providerAdapter struct {
	svc            *service.Service
	oauthEnabled   bool
	oauthPublicURL string
}

// VerifyToken 校验静态令牌；启用 OAuth 时回退校验 OAuth 访问令牌。
func (a providerAdapter) VerifyToken(plain string) (*plugin.Identity, error) {
	user, err := a.svc.VerifyToken(plain)
	if err == nil {
		return &plugin.Identity{ID: user.ID, Name: user.Name, Status: user.Status, Roles: user.Roles}, nil
	}
	if a.oauthEnabled {
		if oauthUser, oErr := a.svc.VerifyOAuthAccessToken(plain, a.oauthPublicURL); oErr == nil && oauthUser != nil {
			return &plugin.Identity{ID: oauthUser.ID, Name: oauthUser.Name, Status: oauthUser.Status, Roles: oauthUser.Roles}, nil
		}
	}
	return nil, err
}

// VerifySignedContext 按流水线名与入参校验 hbsc1: 签名票据。
func (a providerAdapter) VerifySignedContext(token, pipelineName string, inputs map[string]any) (*plugin.Identity, error) {
	return a.VerifySignedContextExpect(token, pipelineName, inputs, "", "")
}

// VerifySignedContextExpect 校验 hbsc1: 令牌，并核对期望的签名身份与可选签发方。
func (a providerAdapter) VerifySignedContextExpect(token, pipelineName string, inputs map[string]any, issuer, capacity string) (*plugin.Identity, error) {
	user, err := a.svc.VerifyPipelineContextExpect(token, pipelineName, inputs, issuer, capacity)
	if err != nil {
		return nil, ErrUnauthorized
	}
	return &plugin.Identity{ID: user.ID, Name: user.Name, Status: user.Status, Roles: user.Roles}, nil
}

// IssueBoundPipelineToken 按渠道绑定签发目标流水线的请求人令牌。
func (a providerAdapter) IssueBoundPipelineToken(channel, externalID, pipeline string, inputs map[string]any) (string, error) {
	return a.svc.IssueBoundPipelineToken(channel, externalID, pipeline, inputs)
}
