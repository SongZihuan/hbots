package plugin

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// ValueProvider resolves a key from a specific backend (e.g. env, 1Password/op, HashiCorp Vault, config).
// The signature uses only standard library types so downstream secret subsystems can
// satisfy it without importing botgate.
type ValueProvider interface {
	Get(ctx context.Context, key string) (string, error)
}

// ValueResolver resolves namespaced keys (e.g. namespace="op", key="gh_token",
// namespace="runner", key="token", or namespace="" falling back to the default "env" provider).
type ValueResolver interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}

// StepState holds execution context available to a StepExecutor.
// For stateless Query pipelines, Run is nil.
type StepState struct {
	Run          *gate.Run
	Inputs       map[string]any
	StepOut      map[string]map[string]any
	Vars         ValueResolver
	Secrets      ValueResolver
	SetRunVar    func(key, value string)
	SetRunSecret func(key, value string)
}

// StepModeMask specifies which pipeline execution modes a StepExecutor supports.
type StepModeMask uint8

const (
	StepSync  StepModeMask           = 1 << iota // allowed in sync pipelines
	StepAsync                                    // allowed in async pipelines
	StepBoth  = StepSync | StepAsync             // allowed in both sync and async pipelines
)

// StepCapabilities declares the two-dimensional constraints of a StepExecutor:
//   - ReadOnly: whether the step is side-effect-free (allowed in query & guard & command) or mutating (command run_* only)
//   - Modes:    which execution modes the step supports (StepSync, StepAsync, or StepBoth)
type StepCapabilities struct {
	ReadOnly bool
	Modes    StepModeMask
}

// Allows reports whether a step with these capabilities can run in a pipeline of (kind, mode).
func (c StepCapabilities) Allows(kind gate.PipelineKind, mode gate.ExecutionMode) bool {
	if kind == gate.KindQuery && !c.ReadOnly {
		return false
	}
	modes := c.Modes
	if modes == 0 {
		modes = StepBoth
	}
	switch mode {
	case gate.ModeSync:
		return modes&StepSync != 0
	case gate.ModeAsync:
		return modes&StepAsync != 0
	default:
		return false
	}
}

// StepCapabilityProvider is an optional interface that a StepExecutor can implement
// to declare its own side-effect and execution-mode constraints.
// Executors that do not implement it default to mutating + StepBoth (command-only, sync & async).
type StepCapabilityProvider interface {
	Capabilities() StepCapabilities
}

// CapabilitiesOf returns the effective StepCapabilities for any StepExecutor.
func CapabilitiesOf(exec StepExecutor) StepCapabilities {
	if p, ok := exec.(StepCapabilityProvider); ok {
		caps := p.Capabilities()
		if caps.Modes == 0 {
			caps.Modes = StepBoth
		}
		return caps
	}
	return StepCapabilities{ReadOnly: false, Modes: StepBoth}
}

// StepExecutor executes one concrete step type inside a pipeline (e.g. auth.verify, http.get, kv.get, sys).
type StepExecutor interface {
	Type() string
	Execute(ctx context.Context, step gate.StepSpec, state *StepState) (map[string]any, error)
}

// Host exposes standard Core services to a Plugin's background loop after boot.
type Host interface {
	Gate() gate.Gate
}

// Registrar lets a Plugin register its capabilities (Steps, Var/Secret Providers,
// or background workers) into BotGate at startup.
type Registrar interface {
	Host() Host
	RegisterStep(exec StepExecutor)
	RegisterVarProvider(namespace string, p ValueProvider)
	RegisterSecretProvider(namespace string, p ValueProvider)
	AddBackground(name string, fn func(ctx context.Context, host Host) error)
}

// Plugin is a pluggable capability module (e.g. auth, env, http, kv, work, cron, channel,
// or an enterprise's OIDC/SSO, 1Password/Vault provider, scheduler, or IM gateway).
type Plugin interface {
	Name() string
	Register(r Registrar) error
}

// Notifier is the in-process notify delivery contract shared across plugins.
type Notifier interface {
	Notify(ctx context.Context, to, kind string, payload map[string]any) error
}

// NotifierProvider is implemented by the notify plugin.
type NotifierProvider interface {
	Notifier() Notifier
}

// NotifierConsumer is implemented by plugins that emit notify events without persisting caller tokens.
type NotifierConsumer interface {
	SetNotifier(Notifier)
}
