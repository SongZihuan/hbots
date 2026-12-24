// Package secret provides the entry facade for the encrypted secret store
// service and its decoupled BotGate plugin adapter.
package secret

import (
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/secret/internal/plugin"
	"github.com/SongZihuan/hbots/secret/internal/service"
)

// Service is the encrypted secret store service.
type Service = service.Service

// Resolver resolves stored secret values by key.
type Resolver = service.Resolver

// Config configures the encrypted secret store service.
type Config = service.Config

// NewService opens the encrypted secret store service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// Seal encrypts plaintext to serverPubKey using X25519 + HKDF-SHA256 + AES-256-GCM.
func Seal(serverPubKey []byte, plaintext string) ([]byte, error) {
	return service.Seal(serverPubKey, plaintext)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *Service, namespace string) contract.Plugin {
	if svc == nil {
		return plugin.New(nil, namespace)
	}
	return plugin.New(svc.Resolver(), namespace)
}
