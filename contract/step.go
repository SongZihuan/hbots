package contract

import (
	"bytes"
	"context"
	"encoding/json"
)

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

// UnmarshalJSON preserves integer precision in step config.
// Async activities decode this payload with encoding/json; without UseNumber,
// integers above 2^53 become float64 and no longer match the signed inputs.
func (s *StepSpec) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID     string          `json:"id"`
		Type   string          `json:"type"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.ID = raw.ID
	s.Type = raw.Type
	if len(raw.Config) == 0 || string(raw.Config) == "null" {
		s.Config = nil
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw.Config))
	dec.UseNumber()
	return dec.Decode(&s.Config)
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
type StepState struct {
	Run          *RunMeta
	Inputs       map[string]any
	StepOut      map[string]map[string]any
	Vars         ValueResolver
	Secrets      ValueResolver
	SetRunVar    func(key, value string)
	SetRunSecret func(key, value string)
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
