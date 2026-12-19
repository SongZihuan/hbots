package app

import (
	"github.com/SongZihuan/hbots/botgate/internal/config"
	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
	"github.com/SongZihuan/hbots/botgate/internal/server"
)

// Config is the strongly-typed root configuration for the BotGate server application.
type Config struct {
	Engine  engine.Config              `koanf:"engine" json:"engine" yaml:"engine"`
	Server  server.Config              `koanf:"server" json:"server" yaml:"server"`
	Plugins map[string]pluginhost.Spec `koanf:"plugins" json:"plugins,omitempty" yaml:"plugins,omitempty"`
}

// DefaultConfig returns the complete default server configuration.
func DefaultConfig() Config {
	return Config{
		Engine: engine.DefaultConfig(),
		Server: server.DefaultConfig(),
	}
}

// Validate checks host-level configuration invariants (Engine and Server).
// Plugin-internal payloads (pluginhost.Spec.Config) are validated by each plugin itself.
func (c Config) Validate() error {
	if err := c.Engine.Validate(); err != nil {
		return err
	}
	if err := c.Server.Validate(); err != nil {
		return err
	}
	return nil
}

// PluginSpecOf returns the pluginhost.Spec for name (or a zero spec, which defaults to enabled).
func (c Config) PluginSpecOf(name string) pluginhost.Spec {
	if c.Plugins == nil {
		return pluginhost.Spec{}
	}
	return c.Plugins[name]
}

// LoadConfig loads and validates the four-layer server Config:
// defaults -> config file -> env (BOTGATE_*) -> CLI --set overrides.
func LoadConfig(configFile string, setOverrides []string) (Config, error) {
	cfg, err := config.Load(DefaultConfig(),
		config.WithFile(configFile),
		config.WithSetOverrides(setOverrides),
	)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
