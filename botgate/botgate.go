// Package botgate is the public embedding facade for the BotGate microkernel.
package botgate

import (
	"context"
	"fmt"
	"sync"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Instance is an assembled BotGate kernel.
type Instance struct {
	app *app.App

	mu                 sync.Mutex
	closed             bool
	running            bool
	backgroundsStarted bool
	runCancel          context.CancelFunc
	runDone            chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// New assembles a kernel from a caller-populated Config and optional plugins or providers.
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
	hosted, err := app.New(engine.Config{
		DBPath:          cfg.DBPath,
		WorkflowsDBPath: cfg.WorkflowsDBPath,
		PipelinesDir:    cfg.PipelinesDir,
		PipelineStore:   cfg.PipelineStore,
		CallLimits:      cfg.CallLimits,
		WorkerName:      cfg.WorkerName,
	}, o.plugins...)
	if err != nil {
		return nil, err
	}
	for _, item := range o.vars {
		hosted.Engine.RegisterVarProvider(item.namespace, item.provider)
	}
	for _, item := range o.secrets {
		hosted.Engine.RegisterSecretProvider(item.namespace, item.provider)
	}
	return &Instance{app: hosted}, nil
}

// Gate returns the public inbound Command/Query contract.
func (i *Instance) Gate() gate.Gate {
	if i == nil || i.app == nil {
		return nil
	}
	return i.app.Gate
}

// AddBackground registers a supervised loop that can call Gate while Run is active.
func (i *Instance) AddBackground(name string, fn func(context.Context) error) {
	if i == nil || i.app == nil || fn == nil {
		return
	}
	i.mu.Lock()
	closed := i.closed
	i.mu.Unlock()
	if !closed {
		i.app.AddBackground(name, fn)
	}
}

// Run starts the kernel and blocks until ctx is cancelled or a background task fails.
func (i *Instance) Run(ctx context.Context) error {
	if i == nil || i.app == nil {
		return fmt.Errorf("botgate instance is nil")
	}
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return fmt.Errorf("botgate instance is closed")
	}
	if i.running {
		i.mu.Unlock()
		return fmt.Errorf("botgate instance is already running")
	}
	runCtx, cancel := context.WithCancel(ctx)
	i.runCancel, i.runDone, i.running = cancel, make(chan struct{}), true
	done := i.runDone
	i.mu.Unlock()
	defer func() {
		cancel()
		i.mu.Lock()
		i.running = false
		i.mu.Unlock()
		close(done)
	}()

	if err := i.app.Engine.Start(runCtx); err != nil {
		return err
	}
	i.mu.Lock()
	i.backgroundsStarted = true
	i.mu.Unlock()
	return i.app.Supervisor.Run(runCtx)
}

// Close stops any active Run, releases plugin background resources, and closes the engine.
// It is safe to call more than once.
func (i *Instance) Close() error {
	if i == nil || i.app == nil {
		return nil
	}
	i.closeOnce.Do(func() {
		i.mu.Lock()
		i.closed = true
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
		if !started && i.app.Supervisor != nil {
			drainCtx, stop := context.WithCancel(context.Background())
			stop()
			i.app.Supervisor.StartAsync(drainCtx)
		}
		i.closeErr = i.app.Close()
	})
	return i.closeErr
}

var _ plugin.BackgroundHost = (*Instance)(nil)
