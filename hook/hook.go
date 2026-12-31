// Package hook provides the entry facade for inbound webhook callbacks
// and its decoupled BotGate plugin adapter.
package hook

import (
	"net/http"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/hook/internal/plugin"
	"github.com/SongZihuan/hbots/hook/internal/service"
)

// Service is the inbound webhook service.
type Service = service.Service

// Config configures inbound webhook endpoints and storage.
type Config = service.Config

// Endpoint binds one callback name to a secret, dedup path, and pipeline.
type Endpoint = service.Endpoint

// Runner executes the configured pipeline without attaching a user identity.
type Runner = service.Runner

// SecretLookup reads a stored validation secret by name.
type SecretLookup = service.SecretLookup

// DefaultConfig returns hook storage defaults. Paths stay relative until the caller resolves them.
func DefaultConfig() Config { return service.DefaultConfig() }

// NewService opens the inbound webhook service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

func (a providerAdapter) Status() any { return a.svc.Status() }

// Handler returns the HTTP handler for POST /v1/hooks/{name}.
func Handler(svc *Service) http.Handler {
	if svc == nil {
		return nil
	}
	return svc.Handler()
}
