// Package botgate is the public embedding facade for the BotGate microkernel.
// Callers assemble and run the kernel through New, Gate, AddBackground, Run, and Close
// without importing botgate/internal.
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

// Instance is a running or assembled BotGate kernel.
type Instance struct {
	app       *app.App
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
	i.app.AddBackground(name, fn)
}

// Run starts the kernel and blocks until ctx is cancelled or a background task fails.
func (i *Instance) Run(ctx context.Context) error {
	if i == nil || i.app == nil {
		return fmt.Errorf("botgate instance is nil")
	}
	return i.app.Run(ctx)
}

// Close releases kernel resources. It is safe to call more than once.
func (i *Instance) Close() error {
	if i == nil || i.app == nil {
		return nil
	}
	i.closeOnce.Do(func() {
		i.closeErr = i.app.Close()
	})
	return i.closeErr
}

var _ plugin.BackgroundHost = (*Instance)(nil)
