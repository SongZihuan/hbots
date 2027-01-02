package pipeline

import (
	"context"
	"errors"

	"github.com/SongZihuan/hbots/contract"
)

// PipelineKind 区分会产生状态变更的 Command 与只读的 Query。
type PipelineKind = contract.PipelineKind

const (
	// KindCommand 表示可能修改状态的命令型流水线。
	KindCommand = contract.KindCommand
	// KindQuery 表示只读的查询型流水线。
	KindQuery = contract.KindQuery
)

// ExecutionMode 控制流水线是同步执行（完成时返回）还是异步执行（交由持久化运行时后返回 RunID）。
type ExecutionMode = contract.ExecutionMode

const (
	// ModeSync 表示同步内联执行并直接返回 Output。
	ModeSync = contract.ModeSync
	// ModeAsync 表示交由持久化运行时异步执行并返回 pending 状态的 RunID。
	ModeAsync = contract.ModeAsync
)

// StageKind 区分只读门禁阶段（guard）与业务执行阶段（run）。
type StageKind string

const (
	// StageGuard 表示只读门禁阶段。
	StageGuard StageKind = "guard"
	// StageRun 表示执行阶段。
	StageRun StageKind = "run"
)

// PipelineStage 表示 Starlark 流水线中按顺序排列的单个顶层阶段函数。
type PipelineStage struct {
	// Name 是顶层函数名称。
	Name string `json:"name"`
	// Kind 是该阶段的类型（guard 或 run）。
	Kind StageKind `json:"kind"`
}

// StepSpec 定义调用插件 StepExecutor 的原子步骤规格（例如 http.get、kv.get、auth.verify）。
type StepSpec = contract.StepSpec

// Pipeline 表示从流水线源（如 Starlark *.star 文件）加载并解析后的确定性工作流定义。
// 内核本身保持被动，不包含用户、鉴权或触发器的概念。
type Pipeline struct {
	Name        string            `json:"name"`
	Kind        PipelineKind      `json:"kind"`
	Mode        ExecutionMode     `json:"mode"`
	Description string            `json:"description,omitempty"`
	Inputs      map[string]string `json:"inputs,omitempty"`
	MaxDepth    *int              `json:"max_depth,omitempty"`
	MaxCalls    *int              `json:"max_calls,omitempty"`
	FileName    string            `json:"file_name,omitempty"`
	Script      string            `json:"-"`
	Stages      []PipelineStage   `json:"stages,omitempty"`
	Steps       []StepSpec        `json:"steps,omitempty"`
}

// Validate 校验 Pipeline 声明的 (Kind, Mode) 组合及调用限制是否合法：
//   - Kind 必须为 "query" 或 "command"；
//   - Mode 必须为 "sync" 或 "async"；
//   - "query" 流水线必须始终使用 "sync" 模式；
//   - MaxDepth 和 MaxCalls（若指定）必须 >= -1。
func (p *Pipeline) Validate() error {
	if p == nil {
		return errors.New("pipeline is nil")
	}
	if p.Name == "" {
		return errors.New("pipeline name is required")
	}
	switch p.Kind {
	case KindQuery:
		if p.Mode != ModeSync {
			return errors.New("query pipeline must use mode=\"sync\"")
		}
	case KindCommand:
		if p.Mode != ModeSync && p.Mode != ModeAsync {
			return errors.New("command pipeline must declare mode=\"sync\" or mode=\"async\"")
		}
	default:
		return errors.New("pipeline must declare kind=\"query\" or kind=\"command\"")
	}
	if p.MaxDepth != nil && *p.MaxDepth < Unlimited {
		return errors.New("pipeline max_depth must be >= -1")
	}
	if p.MaxCalls != nil && *p.MaxCalls < Unlimited {
		return errors.New("pipeline max_calls must be >= -1")
	}
	return nil
}

// EffectiveKind 返回流水线声明的 PipelineKind。
func (p *Pipeline) EffectiveKind() PipelineKind {
	return p.Kind
}

// ShouldRunAsync 报告该流水线是否应通过持久化异步运行时执行。
func (p *Pipeline) ShouldRunAsync() bool {
	return p.Kind == KindCommand && p.Mode == ModeAsync
}

// EffectiveStages 返回流水线的阶段列表；若未显式声明则返回默认的单 run 阶段。
func (p *Pipeline) EffectiveStages() []PipelineStage {
	if p != nil && len(p.Stages) > 0 {
		return p.Stages
	}
	return []PipelineStage{{Name: "run", Kind: StageRun}}
}

// LeadingGuardCount 返回流水线开头连续 guard 阶段的数量。
func (p *Pipeline) LeadingGuardCount() int {
	stages := p.EffectiveStages()
	n := 0
	for _, st := range stages {
		if st.Kind != StageGuard {
			break
		}
		n++
	}
	return n
}

// Repository 定义按名查询与列出已加载流水线的只读仓储接口。
type Repository interface {
	Get(ctx context.Context, name string) (*Pipeline, error)
	List(ctx context.Context) ([]*Pipeline, error)
}
