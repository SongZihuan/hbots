// Package auth provides the entry facade for the identity service and its
// decoupled BotGate plugin adapter.
package auth

import (
	"github.com/SongZihuan/hbots/auth/internal/plugin"
	"github.com/SongZihuan/hbots/auth/internal/service"
	"github.com/SongZihuan/hbots/contract"
)

// Service is the identity service.
type Service = service.Service

// Config configures the identity service.
type Config = service.Config

// Identity is a verified identity snapshot returned to BotGate plugins.
type Identity = plugin.Identity

// RequestContext, SignedContext, and User re-exports for request-bound internal tickets.
type (
	User           = service.User
	RequestContext = service.RequestContext
	SignedContext  = service.SignedContext
)

const (
	SignedContextPrefix = service.SignedContextPrefix
	IssuerGateway       = service.IssuerGateway
	CapacityRequester   = service.CapacityRequester
)

var ErrUnauthorized = service.ErrUnauthorized

func IsSignedContext(token string) bool                     { return service.IsSignedContext(token) }
func EncodeSignedContext(s SignedContext) (string, error)   { return service.EncodeSignedContext(s) }
func DecodeSignedContext(tok string) (SignedContext, error) { return service.DecodeSignedContext(tok) }
func CanonicalInputParams(in map[string]any) (map[string]string, error) {
	return service.CanonicalInputParams(in)
}

// OAuth domain types and constants.
type (
	OAuthClient              = service.OAuthClient
	OAuthGrant               = service.OAuthGrant
	OAuthAuthCode            = service.OAuthAuthCode
	OAuthCodeExchangeRequest = service.OAuthCodeExchangeRequest
	OAuthRefreshRequest      = service.OAuthRefreshRequest
	OAuthTokenResponse       = service.OAuthTokenResponse
	OAuthSessionInfo         = service.OAuthSessionInfo
)

const (
	DefaultOAuthGrantTTL        = service.DefaultOAuthGrantTTL
	DefaultOAuthAuthCodeTTL     = service.DefaultOAuthAuthCodeTTL
	DefaultOAuthAccessTokenTTL  = service.DefaultOAuthAccessTokenTTL
	DefaultOAuthRefreshTokenTTL = service.DefaultOAuthRefreshTokenTTL
)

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

// OAuth URI and PKCE validation helpers shared with protocol adapters.
func ValidateOAuthRedirectURIs(uris []string) error {
	return service.ValidateOAuthRedirectURIs(uris)
}

func ValidateOAuthRedirectURI(raw string) error {
	return service.ValidateOAuthRedirectURI(raw)
}

func MatchOAuthRedirectURI(registeredURIs []string, requested string) bool {
	return service.MatchOAuthRedirectURI(registeredURIs, requested)
}

func IsValidOAuthCodeChallenge(s string) bool {
	return service.IsValidOAuthCodeChallenge(s)
}

func IsReverseDomainScheme(scheme string) bool {
	return service.IsReverseDomainScheme(scheme)
}

// PluginOption configures optional behavior for NewPlugin.
type PluginOption func(*pluginOptions)

type pluginOptions struct {
	oauthEnabled   bool
	oauthPublicURL string
}

// WithOAuth enables OAuth 2.1 access token verification on the execution-plane auth plugin.
// Service.VerifyToken remains strictly limited to static tokens.
func WithOAuth(publicURL string) PluginOption {
	return func(o *pluginOptions) {
		o.oauthEnabled = true
		o.oauthPublicURL = publicURL
	}
}

// NewService opens the identity service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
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

type providerAdapter struct {
	svc            *service.Service
	oauthEnabled   bool
	oauthPublicURL string
}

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
