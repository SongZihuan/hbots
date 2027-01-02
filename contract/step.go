package contract

import (
	"bytes"
	"context"
	"encoding/json"
)

// PipelineKind 区分命令流水线与查询流水线。
type PipelineKind string

// KindCommand 与 KindQuery 分别表示命令型和查询型流水线。
const (
	KindCommand PipelineKind = "command"
	KindQuery   PipelineKind = "query"
)

// ExecutionMode 控制流水线的同步或异步执行模式。
type ExecutionMode string

// ModeSync 与 ModeAsync 分别表示同步和异步执行模式。
const (
	ModeSync  ExecutionMode = "sync"
	ModeAsync ExecutionMode = "async"
)

// StepModeMask 指定 [StepExecutor] 支持的执行模式位掩码。
type StepModeMask uint8

// StepSync、StepAsync 与 StepBoth 分别表示同步、异步以及双模式支持。
const (
	StepSync StepModeMask = 1 << iota
	StepAsync
	StepBoth = StepSync | StepAsync
)

// StepCapabilities 声明步骤执行器的副作用属性与执行模式约束。
type StepCapabilities struct {
	ReadOnly bool
	Modes    StepModeMask
}

// Allows 报告当前能力声明是否允许在指定的流水线类型与执行模式下运行。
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

// StepCapabilityProvider 允许 [StepExecutor] 主动声明自身能力约束。
type StepCapabilityProvider interface {
	Capabilities() StepCapabilities
}

// CapabilitiesOf 返回 exec 的实际生效能力声明；未实现提供者接口时默认可写且双模式。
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

// StepSpec 定义交由 [StepExecutor] 执行的原子动作描述。
type StepSpec struct {
	ID     string         `json:"id"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config,omitempty"`
}

// UnmarshalJSON 反序列化步骤描述并保留配置中的大整数精度。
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

// RunMeta 表示暴露给 [StepExecutor] 的只读运行元数据。
type RunMeta struct {
	ID           string
	PipelineName string
	ActorID      string
	Inputs       map[string]any
}

// StepState 保存步骤执行时可访问的上下文状态；无状态查询流水线中 Run 为 nil。
type StepState struct {
	Run          *RunMeta
	Inputs       map[string]any
	StepOut      map[string]map[string]any
	Vars         ValueResolver
	Secrets      ValueResolver
	SetRunVar    func(key, value string)
	SetRunSecret func(key, value string)
}

// StepExecutor 在流水线内执行一种具体类型的步骤。
type StepExecutor interface {
	Type() string
	Execute(ctx context.Context, step StepSpec, state *StepState) (map[string]any, error)
}

// StepNamespaceBinder 可选地声明步骤运行所需的命名空间列表。
type StepNamespaceBinder interface {
	BoundNamespaces() []string
}
