// Package host is the minimal public embedding contract for assembling a BotGate
// server from another module. It re-exports internal/app entry points so callers
// such as hbots can start the gateway without importing botgate/internal.
package host

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
	"github.com/SongZihuan/hbots/botgate/internal/validate"
)

// Config is the strongly-typed root configuration for a BotGate server.
type Config = app.Config

// InitSummary reports the resolved paths initialized by Init.
type InitSummary = app.InitSummary

// App is the assembled BotGate application host.
type App = app.App

// Report is the aggregated result of a read-only pipeline validation run.
type Report = validate.Report

// DefaultConfig returns the complete default server configuration.
func DefaultConfig() Config {
	return app.DefaultConfig()
}

// Init initializes the Core runs database using cfg.
func Init(ctx context.Context, cfg Config) (InitSummary, error) {
	return app.Init(ctx, cfg)
}

// Build assembles the full standard BotGate application from cfg.
func Build(cfg Config) (*App, error) {
	return app.Build(cfg)
}

// Serve builds the standard BotGate application from cfg and runs until ctx is cancelled
// or a fatal background error occurs.
func Serve(ctx context.Context, cfg Config) error {
	return app.Serve(ctx, cfg)
}

// EnsurePluginMap allocates cfg.Plugins when the caller left it unset.
func EnsurePluginMap(cfg *Config) {
	if cfg != nil && cfg.Plugins == nil {
		cfg.Plugins = map[string]pluginhost.Spec{}
	}
}

// CheckPipelines statically validates *.star pipelines against the enabled plugin set.
// It does not read configuration files or environment variables.
func CheckPipelines(pipelinesDir string, plugins map[string]pluginhost.Spec) validate.Report {
	specs := make(map[string]validate.PluginSpec, len(plugins))
	for name, spec := range plugins {
		specs[name] = validate.PluginSpec{Enabled: spec.Enabled}
	}
	return validate.Check(validate.Options{PipelinesDir: pipelinesDir, Plugins: specs})
}

// Check statically validates cfg pipelines. Callers resolve paths before invoking it.
func Check(cfg Config) Report {
	return CheckPipelines(cfg.Engine.PipelinesDir, cfg.Plugins)
}
