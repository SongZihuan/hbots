package engine

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/botgate/internal/internal/core"
	"github.com/SongZihuan/hbots/botgate/internal/internal/pipeline"
	"github.com/SongZihuan/hbots/botgate/internal/internal/store"
	"github.com/SongZihuan/hbots/botgate/internal/internal/workflow"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Config holds Core execution engine options.
// Engine has ZERO dependency on Supervisor, HTTP transport, or any Plugin package.
type Config struct {
	DBPath          string                  `koanf:"db_path" json:"db_path" yaml:"db_path"`
	WorkflowsDBPath string                  `koanf:"workflows_db_path" json:"workflows_db_path" yaml:"workflows_db_path"`
	PipelinesDir    string                  `koanf:"pipelines_dir" json:"pipelines_dir" yaml:"pipelines_dir"`
	PipelineStore   gate.PipelineStore `koanf:"-" json:"-" yaml:"-"` // Optional custom PipelineStore; defaults to FSPipelineStore(PipelinesDir)
	CallLimits      gate.CallLimits    `koanf:"call_limits" json:"call_limits" yaml:"call_limits"`
	WorkerName      string                  `koanf:"worker_name" json:"worker_name" yaml:"worker_name"`
}

// DefaultConfig returns explicit defaults for the Core Engine.
func DefaultConfig() Config {
	return Config{
		DBPath:          "./data/botgate.db",
		WorkflowsDBPath: "./data/workflows.db",
		PipelinesDir:    "./pipelines",
		CallLimits: gate.CallLimits{
			MaxDepth: gate.DefaultMaxDepth,
			MaxCalls: gate.DefaultMaxCalls,
		},
		WorkerName: "botgate-main",
	}
}

// Validate checks Core Engine configuration invariants.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("engine.db_path is required")
	}
	if c.WorkflowsDBPath == "" {
		return fmt.Errorf("engine.workflows_db_path is required")
	}
	if c.PipelineStore == nil && c.PipelinesDir == "" {
		return fmt.Errorf("engine.pipelines_dir is required")
	}
	if c.CallLimits.MaxDepth < gate.Unlimited {
		return fmt.Errorf("engine.call_limits.max_depth must be >= -1, got %d", c.CallLimits.MaxDepth)
	}
	if c.CallLimits.MaxCalls < gate.Unlimited {
		return fmt.Errorf("engine.call_limits.max_calls must be >= -1, got %d", c.CallLimits.MaxCalls)
	}
	return nil
}

// Init initializes botgate.db (Core `runs` table).
func Init(_ context.Context, dbPath string) error {
	if dbPath == "" {
		dbPath = "./data/botgate.db"
	}
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		return err
	}
	return st.Close()
}

// Instance represents a pure Core Engine (Store + Workflow runner + Gate + registries).
// Lifecycle orchestration of external background tasks belongs to internal/app + internal/supervisor.
type Instance struct {
	Store    *store.SQLiteStore
	Workflow *workflow.Runner
	Gate     gate.Gate

	coreEngine *core.Engine
	registry   *pipeline.Registry
	vars       *core.ProviderRegistry
	secrets    *core.ProviderRegistry
}

// New constructs a pure Core Engine without mounting plugins or starting background workers.
func New(cfg Config) (*Instance, error) {
	dbPath := cfg.DBPath
	if dbPath == "" {
		dbPath = "./data/botgate.db"
	}
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		return nil, err
	}

	pipeStore := cfg.PipelineStore
	if pipeStore == nil {
		pipeDir := cfg.PipelinesDir
		if pipeDir == "" {
			pipeDir = "./pipelines"
		}
		fsStore, err := store.OpenFSPipelineStore(pipeDir, pipeline.ParseStarlark)
		if err != nil {
			_ = st.Close()
			return nil, err
		}
		pipeStore = fsStore
	}
	repo := pipeline.NewRepo(pipeStore)

	vars := core.NewProviderRegistry("env")
	secrets := core.NewProviderRegistry("env")
	sysListExec := &pipeline.SysListPipelinesExecutor{Pipelines: repo}
	sysEmitExec := &pipeline.SysEmitEventExecutor{}
	coreExecutors := []plugin.StepExecutor{
		&pipeline.LogExecutor{},
		sysListExec,
		sysEmitExec,
	}
	registry := pipeline.NewRegistry(coreExecutors...)

	wfDBPath := cfg.WorkflowsDBPath
	if wfDBPath == "" {
		wfDBPath = "./data/workflows.db"
	}
	wf, err := workflow.NewRunner(wfDBPath, cfg.WorkerName, st, vars, secrets, registry)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("init durable workflow runner: %w", err)
	}
	sysEmitExec.Workflow = wf

	scriptRunner := &pipeline.SyncScriptRunner{Registry: registry}
	eng := core.NewEngine(core.EngineDeps{
		Store:      st,
		Pipelines:  repo,
		Workflow:   wf,
		Scripts:    scriptRunner,
		Vars:       vars,
		Secrets:    secrets,
		Executors:  coreExecutors,
		CallLimits: cfg.CallLimits,
	})
	scriptRunner.SetGate(eng)
	wf.SetGate(eng)

	return &Instance{
		Store:      st,
		Workflow:   wf,
		Gate:       eng,
		coreEngine: eng,
		registry:   registry,
		vars:       vars,
		secrets:    secrets,
	}, nil
}

// RegisterStep registers a StepExecutor into both the pipeline registry and core engine.
func (inst *Instance) RegisterStep(exec plugin.StepExecutor) {
	inst.registry.Register(exec)
	inst.coreEngine.RegisterStep(exec)
}

// RegisterVarProvider registers a namespaced variable provider.
func (inst *Instance) RegisterVarProvider(namespace string, p plugin.ValueProvider) {
	inst.vars.Register(namespace, p)
}

// RegisterSecretProvider registers a namespaced secret provider.
func (inst *Instance) RegisterSecretProvider(namespace string, p plugin.ValueProvider) {
	inst.secrets.Register(namespace, p)
}

// Start launches the durable workflow worker.
func (inst *Instance) Start(ctx context.Context) error {
	if err := inst.Workflow.Start(ctx); err != nil {
		return fmt.Errorf("start workflow worker: %w", err)
	}
	return nil
}

// Close shuts down the durable workflow runner and SQLite store.
func (inst *Instance) Close() error {
	err1 := inst.Workflow.Close()
	err2 := inst.Store.Close()
	if err1 != nil {
		return err1
	}
	return err2
}
