package callctx

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// Snapshot 是 Budget 的 JSON 可序列化快照，用于跨越持久化异步工作流边界传递调用预算。
type Snapshot struct {
	Depth    int   `json:"depth"`
	MaxDepth int   `json:"max_depth"`
	Calls    int64 `json:"calls"`
	MaxCalls int   `json:"max_calls"`
}

// Budget 沿 Go context 调用链跟踪嵌套深度与总派生调用次数。
// Depth 在每次派生时拷贝（兄弟调用互不影响），Calls 通过原子计数器在同一调用树内共享。
type Budget struct {
	Depth    int
	MaxDepth int
	MaxCalls int
	calls    *atomic.Int64
}

// New 根据给定限制创建一个 depth=0、calls=0 的根调用预算。
func New(limits pipeline.CallLimits) *Budget {
	norm := limits.Normalize()
	return &Budget{
		Depth:    0,
		MaxDepth: norm.MaxDepth,
		MaxCalls: norm.MaxCalls,
		calls:    &atomic.Int64{},
	}
}

// FromSnapshot 从持久化快照恢复调用预算。若 snap 为 nil，则返回 nil。
func FromSnapshot(snap *Snapshot) *Budget {
	if snap == nil {
		return nil
	}
	c := &atomic.Int64{}
	c.Store(snap.Calls)
	return &Budget{
		Depth:    snap.Depth,
		MaxDepth: snap.MaxDepth,
		MaxCalls: snap.MaxCalls,
		calls:    c,
	}
}

// Snapshot 将当前调用预算状态序列化为快照，用于跨越异步边界传递。
func (b *Budget) Snapshot() *Snapshot {
	if b == nil {
		return nil
	}
	return &Snapshot{
		Depth:    b.Depth,
		MaxDepth: b.MaxDepth,
		Calls:    b.Calls(),
		MaxCalls: b.MaxCalls,
	}
}

// Calls 返回当前预算累计记录的派生调用次数。
func (b *Budget) Calls() int64 {
	if b == nil || b.calls == nil {
		return 0
	}
	return b.calls.Load()
}

// Tighten 根据流水线可选的上限覆盖值返回一个只紧不松的新预算视图。
// 流水线声明的限制相对于当前位置生效（剩余深度 / 剩余调用次数），且不会突破已有上限。
func (b *Budget) Tighten(maxDepth, maxCalls *int) *Budget {
	if b == nil {
		return nil
	}
	out := &Budget{
		Depth:    b.Depth,
		MaxDepth: b.MaxDepth,
		MaxCalls: b.MaxCalls,
		calls:    b.calls,
	}
	if maxDepth != nil && *maxDepth >= 0 {
		candidate := b.Depth + *maxDepth
		if out.MaxDepth == pipeline.Unlimited || candidate < out.MaxDepth {
			out.MaxDepth = candidate
		}
	}
	if maxCalls != nil && *maxCalls >= 0 {
		candidate := int(b.Calls()) + *maxCalls
		if out.MaxCalls == pipeline.Unlimited || candidate < out.MaxCalls {
			out.MaxCalls = candidate
		}
	}
	return out
}

// Derive 为嵌套流水线或步骤调用派生子预算。
// 它会检查 MaxDepth 与 MaxCalls，将子预算副本的 Depth 加一，并将共享调用计数加一。
func (b *Budget) Derive() (*Budget, error) {
	if b == nil {
		return nil, nil
	}
	nextDepth := b.Depth + 1
	if b.MaxDepth >= 0 && nextDepth > b.MaxDepth {
		return nil, fmt.Errorf("%w: max depth %d exceeded", pipeline.ErrCallLimitExceeded, b.MaxDepth)
	}
	if b.calls == nil {
		b.calls = &atomic.Int64{}
	}
	if b.MaxCalls >= 0 {
		nextCalls := b.calls.Add(1)
		if nextCalls > int64(b.MaxCalls) {
			b.calls.Add(-1)
			return nil, fmt.Errorf("%w: max calls %d exceeded", pipeline.ErrCallLimitExceeded, b.MaxCalls)
		}
	} else {
		b.calls.Add(1)
	}
	return &Budget{
		Depth:    nextDepth,
		MaxDepth: b.MaxDepth,
		MaxCalls: b.MaxCalls,
		calls:    b.calls,
	}, nil
}

// budgetKey 是用于在 context.Context 中挂载 Budget 的私有键类型。
type budgetKey struct{}

// WithBudget 将调用预算挂载到 ctx 上。若 b 为 nil，则原样返回 ctx。
func WithBudget(ctx context.Context, b *Budget) context.Context {
	if b == nil {
		return ctx
	}
	return context.WithValue(ctx, budgetKey{}, b)
}

// FromContext 从 ctx 中获取挂载的调用预算；若不存在则返回 nil。
func FromContext(ctx context.Context) *Budget {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(budgetKey{}).(*Budget)
	return b
}

// Derive 基于 ctx 上的调用预算派生深度与调用次数各加一的子 ctx。
// 若 ctx 未挂载预算，则原样返回 ctx。
func Derive(ctx context.Context) (context.Context, error) {
	b := FromContext(ctx)
	if b == nil {
		return ctx, nil
	}
	child, err := b.Derive()
	if err != nil {
		return nil, err
	}
	return WithBudget(ctx, child), nil
}
