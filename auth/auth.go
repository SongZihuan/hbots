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

// NewService opens the identity service.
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

func (a providerAdapter) VerifyToken(plain string) (*plugin.Identity, error) {
	user, err := a.svc.VerifyToken(plain)
	if err != nil {
		return nil, err
	}
	return &plugin.Identity{ID: user.ID, Name: user.Name, Status: user.Status, Roles: user.Roles}, nil
}
