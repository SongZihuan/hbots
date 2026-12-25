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

// TokenFallback verifies a bearer token when static token lookup misses.
type TokenFallback func(plain string) (*Identity, error)

// NewService opens the identity service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
// Optional fallbacks are consulted only when static svc.VerifyToken fails.
func NewPlugin(svc *Service, fallbacks ...TokenFallback) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	var fb TokenFallback
	for _, f := range fallbacks {
		if f != nil {
			fb = f
			break
		}
	}
	return plugin.New(providerAdapter{svc: svc, fallback: fb})
}

type providerAdapter struct {
	svc      *service.Service
	fallback TokenFallback
}

func (a providerAdapter) VerifyToken(plain string) (*plugin.Identity, error) {
	user, err := a.svc.VerifyToken(plain)
	if err == nil {
		return &plugin.Identity{ID: user.ID, Name: user.Name, Status: user.Status, Roles: user.Roles}, nil
	}
	if a.fallback != nil {
		if id, fbErr := a.fallback(plain); fbErr == nil && id != nil {
			return id, nil
		}
	}
	return nil, err
}
