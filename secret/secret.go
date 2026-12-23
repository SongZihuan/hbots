// Package secret provides the entry facade for the encrypted secret store
// service and its decoupled BotGate plugin adapter.
package secret

import (
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/secret/plugin"
	"github.com/SongZihuan/hbots/secret/service"
)

// Config configures the encrypted secret store service.
type Config = service.Config

// NewService opens the encrypted secret store service.
func NewService(cfg Config) (*service.Service, error) {
	return service.New(cfg)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *service.Service, namespace string) contract.Plugin {
	if svc == nil {
		return plugin.New(nil, namespace)
	}
	return plugin.New(svc.Resolver(), namespace)
}
