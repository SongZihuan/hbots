package pluginhost

import (
	"context"
	"fmt"
	"log"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Spec separates app-consumed plugin host settings (envelope) from
// plugin-consumed opaque configuration (payload).
type Spec struct {
	Enabled *bool          `koanf:"enabled" json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Config  map[string]any `koanf:"config" json:"config,omitempty" yaml:"config,omitempty"`
}

// IsEnabled reports whether this plugin is enabled (defaults to true when unset).
func (s Spec) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// Host implements plugin.Host, exposing standard Core services to mounted Plugins.
type Host struct {
	gate gate.Gate
}

var _ plugin.Host = (*Host)(nil)

// NewHost constructs a Host with Core's Gate.
func NewHost(g gate.Gate) *Host {
	return &Host{gate: g}
}

func (h *Host) Gate() gate.Gate { return h.gate }

// Targets wires a Registrar's callbacks to the host application's subsystems
// without coupling internal/pluginhost to Engine or Supervisor packages.
type Targets struct {
	Host         *Host
	OnStep       func(plugin.StepExecutor)
	OnVar        func(namespace string, p plugin.ValueProvider)
	OnSecret     func(namespace string, p plugin.ValueProvider)
	OnBackground func(name string, fn func(ctx context.Context, host plugin.Host) error)
}

// Registrar implements plugin.Registrar and mounts Plugins into Targets.
type Registrar struct {
	targets Targets
	mounted map[string]struct{}
}

var _ plugin.Registrar = (*Registrar)(nil)

// NewRegistrar creates a Registrar backed by targets.
func NewRegistrar(targets Targets) *Registrar {
	return &Registrar{
		targets: targets,
		mounted: make(map[string]struct{}),
	}
}

func (r *Registrar) Host() plugin.Host {
	return r.targets.Host
}

func (r *Registrar) RegisterStep(exec plugin.StepExecutor) {
	if r.targets.OnStep != nil {
		r.targets.OnStep(exec)
	}
}

func (r *Registrar) RegisterVarProvider(namespace string, p plugin.ValueProvider) {
	if r.targets.OnVar != nil {
		r.targets.OnVar(namespace, p)
	}
}

func (r *Registrar) RegisterSecretProvider(namespace string, p plugin.ValueProvider) {
	if r.targets.OnSecret != nil {
		r.targets.OnSecret(namespace, p)
	}
}

func (r *Registrar) AddBackground(name string, fn func(ctx context.Context, host plugin.Host) error) {
	if r.targets.OnBackground != nil {
		r.targets.OnBackground(name, fn)
	}
}

// Mount registers all supplied Plugins in order, rejecting duplicate plugin names.
func (r *Registrar) Mount(plugins ...plugin.Plugin) error {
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
	wireNotifiers(plugins)
	return nil
}

func wireNotifiers(plugins []plugin.Plugin) {
	var notifier plugin.Notifier
	for _, p := range plugins {
		if provider, ok := p.(plugin.NotifierProvider); ok && provider != nil {
			notifier = provider.Notifier()
			break
		}
	}
	if notifier == nil {
		return
	}
	for _, p := range plugins {
		if consumer, ok := p.(plugin.NotifierConsumer); ok && consumer != nil {
			consumer.SetNotifier(notifier)
		}
	}
}
