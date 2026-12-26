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

// GatewaySignedContext is the short-lived HMAC ticket issued by the gateway.
type GatewaySignedContext = service.GatewaySignedContext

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
	DefaultSignedContextTTL     = service.DefaultSignedContextTTL
	SignedContextSecretKey      = plugin.SignedContextSecretKey
	SignedContextPrefix         = service.SignedContextPrefix
)

var (
	ErrSigningKeyRequired   = service.ErrSigningKeyRequired
	ErrInvalidSignedContext = service.ErrInvalidSignedContext
	ErrExpiredSignedContext = service.ErrExpiredSignedContext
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

// IsSignedContext reports whether raw carries the gateway signed-context prefix.
func IsSignedContext(raw string) bool {
	return service.IsSignedContext(raw)
}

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
	user, err := a.svc.VerifyExecutionToken(plain, a.oauthPublicURL, a.oauthEnabled)
	if err != nil {
		return nil, err
	}
	return toIdentity(user), nil
}

func (a providerAdapter) VerifySignedContext(raw string) (*plugin.Identity, error) {
	user, err := a.svc.VerifySignedContext(raw)
	if err != nil {
		return nil, err
	}
	return toIdentity(user), nil
}

func (a providerAdapter) VerifySignedContextForRun(raw, expectedActorID string) (*plugin.Identity, error) {
	user, err := a.svc.VerifySignedContextForRun(raw, expectedActorID)
	if err != nil {
		return nil, err
	}
	return toIdentity(user), nil
}

func toIdentity(user *service.User) *plugin.Identity {
	if user == nil {
		return nil
	}
	return &plugin.Identity{ID: user.ID, Name: user.Name, Status: user.Status, Roles: user.Roles}
}
