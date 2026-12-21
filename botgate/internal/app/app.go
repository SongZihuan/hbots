package app

import (
	"context"
	"log"

	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
	"github.com/SongZihuan/hbots/botgate/internal/server"
	"github.com/SongZihuan/hbots/botgate/internal/supervisor"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// App is the top-level application host that composes peer subsystems:
// Engine (pure execution), Supervisor (background lifecycle), Server (protocol listeners), Config, and PluginHost.
// App has ZERO direct dependency on any concrete plugins/* package.
type App struct {
	Engine     *engine.Instance
	Gate       gate.Gate
	Supervisor *supervisor.Supervisor
	Server     *server.Server

	host        *pluginhost.Host
	pluginCount int
	engCfg      engine.Config
}

// New constructs an App with a pure Engine, Supervisor, and the supplied Plugins mounted.
// Useful for tests and custom assembly without requiring HTTP or a config file.
func New(cfg engine.Config, plugins ...plugin.Plugin) (*App, error) {
	eng, err := engine.New(cfg)
	if err != nil {
		return nil, err
	}

	host := pluginhost.NewHost(eng.Gate)
	sup := supervisor.New()
	reg := pluginhost.NewRegistrar(pluginhost.Targets{
		Host:     host,
		OnStep:   eng.RegisterStep,
		OnVar:    eng.RegisterVarProvider,
		OnSecret: eng.RegisterSecretProvider,
		OnBackground: func(name string, fn func(ctx context.Context, h plugin.Host) error) {
			sup.Add(name, func(ctx context.Context) error {
				return fn(ctx, host)
			})
		},
	})

	if err := reg.Mount(plugins...); err != nil {
		_ = eng.Close()
		return nil, err
	}

	return &App{
		Engine:      eng,
		Gate:        eng.Gate,
		Supervisor:  sup,
		host:        host,
		pluginCount: len(plugins),
		engCfg:      cfg,
	}, nil
}

// AddBackground registers an application-level background task (e.g. HTTP server)
// into the Supervisor.
func (a *App) AddBackground(name string, fn supervisor.TaskFunc) {
	a.Supervisor.Add(name, fn)
}

// Start launches the Engine's durable workflow worker and all supervised background tasks asynchronously.
func (a *App) Start(ctx context.Context) error {
	if err := a.Engine.Start(ctx); err != nil {
		return err
	}
	a.Supervisor.StartAsync(ctx)
	return nil
}

// Run starts the Engine's workflow worker and blocks on Supervisor until ctx is cancelled
// or any supervised task returns a fatal error.
func (a *App) Run(ctx context.Context) error {
	if err := a.Engine.Start(ctx); err != nil {
		return err
	}
	log.Printf("[botgate] app started (db=%s, workflows_db=%s, pipelines=%s, plugins=%d)",
		a.engCfg.DBPath, a.engCfg.WorkflowsDBPath, a.engCfg.PipelinesDir, a.pluginCount)
	return a.Supervisor.Run(ctx)
}

// Close shuts down the Engine's workflow runner and SQLite store.
// If Start launched supervisor tasks, the Start context must already be cancelled
// so plugin lifecycle loops can close their databases before this returns.
func (a *App) Close() error {
	if a.Supervisor != nil {
		a.Supervisor.Wait()
	}
	return a.Engine.Close()
}

// InitSummary reports the resolved paths initialized by Init.
type InitSummary struct {
	DBPath       string
	PipelinesDir string
}

// Init initializes the Core runs database using the strongly-typed application Config.
// It performs zero demo-specific seeding; demo identities and starter pipelines belong to the hbots demo host.
func Init(ctx context.Context, cfg Config) (InitSummary, error) {
	if err := cfg.Engine.Validate(); err != nil {
		return InitSummary{}, err
	}
	if err := engine.Init(ctx, cfg.Engine.DBPath); err != nil {
		return InitSummary{}, err
	}

	return InitSummary{
		DBPath:       cfg.Engine.DBPath,
		PipelinesDir: cfg.Engine.PipelinesDir,
	}, nil
}

// Build assembles the full standard BotGate application (Core Engine, on-demand Plugins,
// HTTP API Server, and Supervisor) from a strongly-typed Config.
func Build(cfg Config) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	loaded, err := pluginhost.DefaultRegistry().Load(cfg.Plugins)
	if err != nil {
		return nil, err
	}

	a, err := New(cfg.Engine, loaded...)
	if err != nil {
		return nil, err
	}

	srv := server.New(cfg.Server, a.Gate)
	a.Server = srv
	srv.RegisterTasks(func(name string, fn func(context.Context) error) {
		a.AddBackground(name, fn)
	})

	return a, nil
}

// Serve builds the standard BotGate application from cfg and runs until ctx is cancelled
// or a fatal background error occurs.
func Serve(ctx context.Context, cfg Config) error {
	a, err := Build(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()
	return a.Run(ctx)
}
