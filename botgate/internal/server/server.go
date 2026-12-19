package server

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/botgate/internal/server/httpapi"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Config holds configuration for all transport protocol servers exposed by BotGate.
type Config struct {
	HTTP httpapi.Config `koanf:"http" json:"http" yaml:"http"`
}

// DefaultConfig returns sensible defaults for all protocol servers.
func DefaultConfig() Config {
	return Config{
		HTTP: httpapi.DefaultConfig(),
	}
}

// Validate checks configuration invariants across all protocol servers.
func (c Config) Validate() error {
	if err := c.HTTP.Validate(); err != nil {
		return fmt.Errorf("server.%w", err)
	}
	return nil
}

// Server aggregates all transport protocol servers (currently HTTP API, and future MCP).
type Server struct {
	HTTP *httpapi.Server
}

// New constructs a Server aggregating all configured protocol servers wrapping g.
func New(cfg Config, g gate.Gate) *Server {
	return &Server{
		HTTP: httpapi.NewServer(cfg.HTTP, g),
	}
}

// RegisterTasks registers each active protocol server's Run loop via add (e.g. App.AddBackground).
func (s *Server) RegisterTasks(add func(name string, fn func(context.Context) error)) {
	if s.HTTP != nil {
		add("http-api", s.HTTP.Run)
	}
}
