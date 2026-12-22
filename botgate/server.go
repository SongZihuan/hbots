package botgate

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
	"github.com/SongZihuan/hbots/botgate/internal/server"
	"github.com/SongZihuan/hbots/botgate/internal/server/httpapi"
	"github.com/SongZihuan/hbots/botgate/internal/validate"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// ServerConfig is the transitional full-server assembly configuration.
// Callers populate this struct themselves; the kernel does not read files or environment variables.
type ServerConfig struct {
	Engine  Config                `koanf:"engine" json:"engine" yaml:"engine"`
	Server  TransportConfig       `koanf:"server" json:"server" yaml:"server"`
	Plugins map[string]PluginSpec `koanf:"plugins" json:"plugins,omitempty" yaml:"plugins,omitempty"`
}

// TransportConfig holds protocol listener settings for the assembled server.
type TransportConfig struct {
	HTTP HTTPConfig `koanf:"http" json:"http" yaml:"http"`
}

// HTTPConfig holds HTTP transport runtime options.
type HTTPConfig struct {
	Addr              string        `koanf:"addr" json:"addr" yaml:"addr"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" json:"read_header_timeout" yaml:"read_header_timeout"`
	ShutdownTimeout   time.Duration `koanf:"shutdown_timeout" json:"shutdown_timeout" yaml:"shutdown_timeout"`
}

// PluginSpec separates host enablement from a plugin's opaque configuration payload.
type PluginSpec struct {
	Enabled *bool          `koanf:"enabled" json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Config  map[string]any `koanf:"config" json:"config,omitempty" yaml:"config,omitempty"`
}

// IsEnabled reports whether this plugin is enabled (defaults to true when unset).
func (s PluginSpec) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// InitSummary reports the resolved paths initialized by Init.
type InitSummary struct {
	DBPath       string
	PipelinesDir string
}

// Issue is one structured static-check finding.
type Issue struct {
	Severity string
	Code     string
	File     string
	Line     int
	Message  string
}

func (i Issue) String() string {
	loc := i.File
	if i.Line > 0 {
		loc = fmt.Sprintf("%s:%d", i.File, i.Line)
	}
	if loc == "" {
		return fmt.Sprintf("%s [%s] %s", i.Severity, i.Code, i.Message)
	}
	return fmt.Sprintf("%s [%s] %s: %s", i.Severity, i.Code, loc, i.Message)
}

// Report is the aggregated result of a read-only pipeline validation run.
type Report struct {
	Issues []Issue
}

// Failed reports whether any error-level issue was recorded.
func (r Report) Failed() bool {
	for _, issue := range r.Issues {
		if issue.Severity != string(validate.SeverityWarning) {
			return true
		}
	}
	return false
}

// Error returns a combined diagnostic, or nil when the report is clean.
func (r Report) Error() error {
	if !r.Failed() {
		return nil
	}
	lines := []string{fmt.Sprintf("校验失败，共 %d 项：", len(r.Issues))}
	for _, issue := range r.Issues {
		lines = append(lines, "- "+issue.String())
	}
	return fmt.Errorf("%s", strings.Join(lines, "\n"))
}

// Server is a transitional assembled gateway runtime.
type Server struct {
	app *app.App
}

// DefaultServerConfig returns the complete default server configuration.
func DefaultServerConfig() ServerConfig {
	engineDefaults := engine.DefaultConfig()
	httpDefaults := httpapi.DefaultConfig()
	return ServerConfig{
		Engine: Config{
			DBPath:          engineDefaults.DBPath,
			WorkflowsDBPath: engineDefaults.WorkflowsDBPath,
			PipelinesDir:    engineDefaults.PipelinesDir,
			CallLimits:      engineDefaults.CallLimits,
			WorkerName:      engineDefaults.WorkerName,
		},
		Server: TransportConfig{
			HTTP: HTTPConfig{
				Addr:              httpDefaults.Addr,
				ReadHeaderTimeout: httpDefaults.ReadHeaderTimeout,
				ShutdownTimeout:   httpDefaults.ShutdownTimeout,
			},
		},
	}
}

// Validate checks server-level configuration invariants.
func (c ServerConfig) Validate() error {
	return c.toApp().Validate()
}

// PluginSpecOf returns the plugin spec for name, or a zero spec that defaults to enabled.
func (c ServerConfig) PluginSpecOf(name string) PluginSpec {
	if c.Plugins == nil {
		return PluginSpec{}
	}
	return c.Plugins[name]
}

// EnsurePluginMap allocates cfg.Plugins when the caller left it unset.
func EnsurePluginMap(cfg *ServerConfig) {
	if cfg != nil && cfg.Plugins == nil {
		cfg.Plugins = map[string]PluginSpec{}
	}
}

// Init initializes the Core runs database using cfg.
func Init(ctx context.Context, cfg ServerConfig) (InitSummary, error) {
	summary, err := app.Init(ctx, cfg.toApp())
	if err != nil {
		return InitSummary{}, err
	}
	return InitSummary{DBPath: summary.DBPath, PipelinesDir: summary.PipelinesDir}, nil
}

// Build assembles the full standard BotGate application from cfg.
func Build(cfg ServerConfig) (*Server, error) {
	hosted, err := app.Build(cfg.toApp())
	if err != nil {
		return nil, err
	}
	return &Server{app: hosted}, nil
}

// Serve builds the standard BotGate application from cfg and runs until ctx is cancelled
// or a fatal background error occurs.
func Serve(ctx context.Context, cfg ServerConfig) error {
	return app.Serve(ctx, cfg.toApp())
}

// Gate returns the public inbound Command/Query contract.
func (s *Server) Gate() gate.Gate {
	if s == nil || s.app == nil {
		return nil
	}
	return s.app.Gate
}

// AddBackground registers an application-level background task.
func (s *Server) AddBackground(name string, fn func(context.Context) error) {
	if s == nil || s.app == nil || fn == nil {
		return
	}
	s.app.AddBackground(name, fn)
}

// Run starts the engine and blocks until ctx is cancelled or a background task fails.
func (s *Server) Run(ctx context.Context) error {
	if s == nil || s.app == nil {
		return fmt.Errorf("botgate server is nil")
	}
	return s.app.Run(ctx)
}

// Close shuts down the assembled server.
func (s *Server) Close() error {
	if s == nil || s.app == nil {
		return nil
	}
	return s.app.Close()
}

// Check statically validates cfg pipelines. Callers resolve paths before invoking it.
func Check(cfg ServerConfig) Report {
	return CheckPipelines(cfg.Engine.PipelinesDir, cfg.Plugins)
}

// CheckPipelines statically validates *.star pipelines against the enabled plugin set.
// It does not read configuration files or environment variables.
func CheckPipelines(pipelinesDir string, plugins map[string]PluginSpec) Report {
	specs := make(map[string]validate.PluginSpec, len(plugins))
	for name, spec := range plugins {
		specs[name] = validate.PluginSpec{Enabled: spec.Enabled}
	}
	return reportFromValidate(validate.Check(validate.Options{PipelinesDir: pipelinesDir, Plugins: specs}))
}

func (c ServerConfig) toApp() app.Config {
	plugins := make(map[string]pluginhost.Spec, len(c.Plugins))
	for name, spec := range c.Plugins {
		plugins[name] = pluginhost.Spec{Enabled: spec.Enabled, Config: spec.Config}
	}
	return app.Config{
		Engine: engine.Config{
			DBPath:          c.Engine.DBPath,
			WorkflowsDBPath: c.Engine.WorkflowsDBPath,
			PipelinesDir:    c.Engine.PipelinesDir,
			PipelineStore:   c.Engine.PipelineStore,
			CallLimits:      c.Engine.CallLimits,
			WorkerName:      c.Engine.WorkerName,
		},
		Server: server.Config{
			HTTP: httpapi.Config{
				Addr:              c.Server.HTTP.Addr,
				ReadHeaderTimeout: c.Server.HTTP.ReadHeaderTimeout,
				ShutdownTimeout:   c.Server.HTTP.ShutdownTimeout,
			},
		},
		Plugins: plugins,
	}
}

func reportFromValidate(in validate.Report) Report {
	out := Report{Issues: make([]Issue, 0, len(in.Issues))}
	for _, issue := range in.Issues {
		out.Issues = append(out.Issues, Issue{
			Severity: string(issue.Severity),
			Code:     issue.Code,
			File:     issue.File,
			Line:     issue.Line,
			Message:  issue.Message,
		})
	}
	return out
}
