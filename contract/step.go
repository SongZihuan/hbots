package contract

import "context"

// PipelineKind distinguishes Commands from Queries.
type PipelineKind string

const (
	KindCommand PipelineKind = "command"
	KindQuery   PipelineKind = "query"
)

// ExecutionMode controls sync vs async pipeline execution.
type ExecutionMode string

const (
	ModeSync  ExecutionMode = "sync"
	ModeAsync ExecutionMode = "async"
)

// StepModeMask specifies which execution modes a StepExecutor supports.
type StepModeMask uint8

const (
	StepSync StepModeMask = 1 << iota
	StepAsync
	StepBoth = StepSync | StepAsync
)

// StepCapabilities declares side-effect and execution-mode constraints.
type StepCapabilities struct {
	ReadOnly bool
	Modes    StepModeMask
}

// Allows reports whether these capabilities can run in (kind, mode).
func (c StepCapabilities) Allows(kind PipelineKind, mode ExecutionMode) bool {
	if kind == KindQuery && !c.ReadOnly {
		return false
	}
	modes := c.Modes
	if modes == 0 {
		modes = StepBoth
	}
	switch mode {
	case ModeSync:
		return modes&StepSync != 0
	case ModeAsync:
		return modes&StepAsync != 0
	default:
		return false
	}
}

// StepCapabilityProvider lets a StepExecutor declare its constraints.
type StepCapabilityProvider interface {
	Capabilities() StepCapabilities
}

// CapabilitiesOf returns the effective StepCapabilities for exec.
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

// StepSpec defines an atomic action invoked on a StepExecutor.
type StepSpec struct {
	ID     string         `json:"id"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config,omitempty"`
}

// RunMeta is the read-only run metadata exposed to a StepExecutor.
type RunMeta struct {
	ID           string
	PipelineName string
	ActorID      string
	Inputs       map[string]any
}

// StepState holds execution context available to a StepExecutor.
// For stateless Query pipelines, Run is nil.
// AdmittedActorID carries the kernel-verified actor ID admitted during this run
// (set only via SetAdmittedActor by Go-layer admission steps or restored from the
// persisted runs.actor_id column, never from mutable Starlark vars).
// ParentActorID carries the enclosing parent run's opaque actor ID for nested
// ctx.query / ctx.command invocations.
type StepState struct {
	Run              *RunMeta
	AdmittedActorID  string
	ParentActorID    string
	Inputs           map[string]any
	StepOut          map[string]map[string]any
	Vars             ValueResolver
	Secrets          ValueResolver
	SetRunVar        func(key, value string)
	SetRunSecret     func(key, value string)
	SetAdmittedActor func(actorID string)
}

// StepExecutor executes one concrete step type inside a pipeline.
type StepExecutor interface {
	Type() string
	Execute(ctx context.Context, step StepSpec, state *StepState) (map[string]any, error)
}

// StepNamespaceBinder optionally declares the namespaces a step needs.
type StepNamespaceBinder interface {
	BoundNamespaces() []string
}
