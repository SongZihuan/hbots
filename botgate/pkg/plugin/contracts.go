package plugin

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/contract"
)

type ValueProvider = contract.ValueProvider
type ValueResolver = contract.ValueResolver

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

type StepModeMask = contract.StepModeMask

const (
	StepSync  = contract.StepSync
	StepAsync = contract.StepAsync
	StepBoth  = contract.StepBoth
)

type StepCapabilities = contract.StepCapabilities
type StepCapabilityProvider = contract.StepCapabilityProvider
type StepNamespaceBinder = contract.StepNamespaceBinder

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

// StepExecutor executes one concrete step type inside a pipeline.
type StepExecutor interface {
	Type() string
	Execute(ctx context.Context, step gate.StepSpec, state *StepState) (map[string]any, error)
}

// Host exposes standard Core services to a Plugin's background loop after boot.
type Host interface {
	Gate() gate.Gate
}

// Registrar lets a Plugin register its capabilities into BotGate at startup.
type Registrar interface {
	Host() Host
	RegisterStep(exec StepExecutor)
	RegisterVarProvider(namespace string, p ValueProvider)
	RegisterSecretProvider(namespace string, p ValueProvider)
	AddBackground(name string, fn func(ctx context.Context, host Host) error)
}

// Plugin is a pluggable capability module.
type Plugin interface {
	Name() string
	Register(r Registrar) error
}

type Notifier = contract.Notifier
type NotifierProvider = contract.NotifierProvider
type NotifierConsumer = contract.NotifierConsumer
