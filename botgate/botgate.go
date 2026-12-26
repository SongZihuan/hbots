// Package botgate is the public embedding facade for the BotGate microkernel.
package botgate

import (
	"context"
	"fmt"
	"log"
	"sort"
	"sync"

	"github.com/SongZihuan/hbots/botgate/internal/core"
	"github.com/SongZihuan/hbots/botgate/internal/pipeline"
	"github.com/SongZihuan/hbots/botgate/internal/store"
	"github.com/SongZihuan/hbots/botgate/internal/supervisor"
	"github.com/SongZihuan/hbots/botgate/internal/workflow"
	"github.com/SongZihuan/hbots/contract"
)

const (
	stateInit = iota
	stateRunning
	stateClosed
)

// Instance is an assembled BotGate kernel.
type Instance struct {
	store      *store.SQLiteStore
	pipelines  *store.FSPipelineStore
	workflow   *workflow.Runner
	engine     *core.Engine
	supervisor *supervisor.Supervisor

	mu                 sync.Mutex
	state              int
	backgroundsStarted bool
	ready              chan struct{}
	runCancel          context.CancelFunc
	runDone            chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// New assembles a kernel from a caller-populated Config and optional plugins.
func New(cfg Config, opts ...Option) (*Instance, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	st, err := store.OpenSQLite(cfg.DBPath)
	if err != nil {
		return nil, err
	}

	fsStore, err := store.OpenFSPipelineStore(cfg.PipelinesDir, pipeline.ParseStarlark)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	repo := pipeline.NewRepo(fsStore)

	vars := core.NewProviderRegistry("env")
	secrets := core.NewProviderRegistry("env")
	sysListExec := &pipeline.SysListPipelinesExecutor{Pipelines: repo}
	sysEmitExec := &pipeline.SysEmitEventExecutor{}
	coreExecutors := []contract.StepExecutor{
		&pipeline.LogExecutor{},
		sysListExec,
		sysEmitExec,
	}
	registry := pipeline.NewRegistry(coreExecutors...)

	wf, err := workflow.NewRunner(cfg.WorkflowsDBPath, cfg.WorkerName, st, vars, secrets, registry)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("init durable workflow runner: %w", err)
	}
	sysEmitExec.Workflow = wf

	scriptRunner := &pipeline.SyncScriptRunner{Registry: registry, SubPipelineSecrets: o.subPipelineSecrets}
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
	wf.SetSubPipelineSecrets(o.subPipelineSecrets)

	sup := supervisor.New()
	reg := &registrar{
		host:    eng,
		mounted: make(map[string]struct{}),
		onStep: func(exec contract.StepExecutor) {
			registry.Register(exec)
			eng.RegisterStep(exec)
		},
		onVar:    vars.Register,
		onSecret: secrets.Register,
		onBackground: func(name string, fn func(ctx context.Context, host contract.Host) error) {
			sup.Add(name, func(ctx context.Context) error {
				return fn(ctx, eng)
			})
		},
	}

	if err := reg.mount(o.plugins...); err != nil {
		_ = wf.Close()
		_ = st.Close()
		return nil, err
	}

	return &Instance{
		store:      st,
		pipelines:  fsStore,
		workflow:   wf,
		engine:     eng,
		supervisor: sup,
		ready:      make(chan struct{}),
	}, nil
}

// ValidatePipeline parses and validates a Starlark pipeline without modifying runtime state.
func ValidatePipeline(fileName, source string) (*Pipeline, error) {
	return pipeline.ParseStarlark(fileName, source)
}

// ListPipelines returns all currently loaded pipelines sorted by name.
func (i *Instance) ListPipelines(ctx context.Context) ([]*Pipeline, error) {
	if i == nil || i.pipelines == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	pipes, err := i.pipelines.List(ctx)
	if err == nil {
		sort.Slice(pipes, func(a, b int) bool { return pipes[a].Name < pipes[b].Name })
	}
	return pipes, err
}

// GetPipeline returns a currently loaded pipeline by name.
func (i *Instance) GetPipeline(ctx context.Context, name string) (*Pipeline, error) {
	if i == nil || i.pipelines == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	return i.pipelines.Get(ctx, name)
}

// ReloadPipelines atomically reloads all *.star pipelines from the configured directory.
func (i *Instance) ReloadPipelines() error {
	if i == nil || i.pipelines == nil {
		return fmt.Errorf("botgate instance is nil")
	}
	return i.pipelines.Reload()
}

// Command executes a state-mutating pipeline (sync fast-path or durable async).
func (i *Instance) Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	if i == nil || i.engine == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	return i.engine.Command(ctx, req)
}

// Query executes a read-only pipeline synchronously.
func (i *Instance) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	if i == nil || i.engine == nil {
		return nil, fmt.Errorf("botgate instance is nil")
	}
	return i.engine.Query(ctx, req)
}

// AddBackground registers a supervised loop. Registration is accepted only before Run.
func (i *Instance) AddBackground(name string, fn func(context.Context) error) {
	if i == nil || i.supervisor == nil || fn == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != stateInit {
		return
	}
	i.supervisor.Add(name, fn)
}

var startWorkflow = func(w *workflow.Runner, ctx context.Context) error {
	return w.Start(ctx)
}

// Ready returns a channel that is closed once the durable workflow worker has started.
func (i *Instance) Ready() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.ready
}

// Run starts the kernel and blocks until ctx is cancelled or a background task fails.
func (i *Instance) Run(ctx context.Context) error {
	if i == nil || i.workflow == nil || i.supervisor == nil {
		return fmt.Errorf("botgate instance is nil")
	}
	i.mu.Lock()
	if i.state != stateInit {
		i.mu.Unlock()
		return fmt.Errorf("botgate instance is not runnable")
	}
	runCtx, cancel := context.WithCancel(ctx)
	i.runCancel, i.runDone, i.state = cancel, make(chan struct{}), stateRunning
	done := i.runDone
	i.mu.Unlock()
	defer func() {
		cancel()
		close(done)
	}()

	if err := runCtx.Err(); err != nil {
		return err
	}
	if err := startWorkflow(i.workflow, runCtx); err != nil {
		return fmt.Errorf("start workflow worker: %w", err)
	}
	i.mu.Lock()
	i.backgroundsStarted = true
	ready := i.ready
	i.mu.Unlock()
	if ready != nil {
		close(ready)
	}
	return i.supervisor.Run(runCtx)
}

// Close stops any active Run, releases plugin background resources, and closes the engine.
// It is safe to call more than once.
// Do not call Close from a supervised background task or request handler; cancel the
// context passed to Run instead, following the same contract as http.Server.Shutdown.
func (i *Instance) Close() error {
	if i == nil {
		return nil
	}
	i.closeOnce.Do(func() {
		i.mu.Lock()
		i.state = stateClosed
		cancel, done := i.runCancel, i.runDone
		i.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
		i.mu.Lock()
		started := i.backgroundsStarted
		i.mu.Unlock()
		if !started && i.supervisor != nil {
			drainCtx, stop := context.WithCancel(context.Background())
			stop()
			i.supervisor.StartAsync(drainCtx)
		}
		if i.supervisor != nil {
			i.supervisor.Wait()
		}
		var err1, err2 error
		if i.workflow != nil {
			err1 = i.workflow.Close()
		}
		if i.store != nil {
			err2 = i.store.Close()
		}
		if err1 != nil {
			i.closeErr = err1
		} else {
			i.closeErr = err2
		}
	})
	return i.closeErr
}

type registrar struct {
	host         contract.Host
	mounted      map[string]struct{}
	onStep       func(contract.StepExecutor)
	onVar        func(namespace string, p contract.ValueProvider)
	onSecret     func(namespace string, p contract.ValueProvider)
	onBackground func(name string, fn func(ctx context.Context, host contract.Host) error)
}

func (r *registrar) Host() contract.Host { return r.host }

func (r *registrar) RegisterStep(exec contract.StepExecutor) {
	if r.onStep != nil {
		r.onStep(exec)
	}
}

func (r *registrar) RegisterVarProvider(namespace string, p contract.ValueProvider) {
	if r.onVar != nil {
		r.onVar(namespace, p)
	}
}

func (r *registrar) RegisterSecretProvider(namespace string, p contract.ValueProvider) {
	if r.onSecret != nil {
		r.onSecret(namespace, p)
	}
}

func (r *registrar) AddBackground(name string, fn func(ctx context.Context, host contract.Host) error) {
	if fn == nil || r.onBackground == nil {
		return
	}
	r.onBackground(name, fn)
}

func (r *registrar) mount(plugins ...contract.Plugin) error {
	for _, p := range plugins {
		if p == nil {
			continue
		}
		name := p.Name()
		if _, dup := r.mounted[name]; dup {
			return fmt.Errorf("duplicate plugin %q", name)
		}
		if err := p.Register(r); err != nil {
			return fmt.Errorf("register plugin %q: %w", name, err)
		}
		r.mounted[name] = struct{}{}
		log.Printf("[botgate] mounted plugin %q", name)
	}
	return nil
}

var _ contract.BackgroundHost = (*Instance)(nil)
