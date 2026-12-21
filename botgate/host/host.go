// Package host is the minimal public embedding contract for assembling a BotGate
// server from another module. It re-exports internal/app entry points so callers
// such as hbots demo can start the gateway without importing botgate/internal.
package host

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/internal/app"
)

// Config is the strongly-typed root configuration for a BotGate server.
type Config = app.Config

// InitSummary reports the resolved paths initialized by Init.
type InitSummary = app.InitSummary

// App is the assembled BotGate application host.
type App = app.App

// LoadConfig loads and validates the four-layer server Config.
func LoadConfig(configFile string, setOverrides []string) (Config, error) {
	return app.LoadConfig(configFile, setOverrides)
}

// Init initializes the Core runs database using cfg.
func Init(ctx context.Context, cfg Config) (InitSummary, error) {
	return app.Init(ctx, cfg)
}

// Build assembles the full standard BotGate application from cfg.
func Build(cfg Config) (*App, error) {
	return app.Build(cfg)
}
