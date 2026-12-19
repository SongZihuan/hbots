package core

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// CallBudgetSnapshot is the JSON-serializable form of CallBudget used across
// durable async workflow boundaries.
type CallBudgetSnapshot struct {
	Depth    int   `json:"depth"`
	MaxDepth int   `json:"max_depth"`
	Calls    int64 `json:"calls"`
	MaxCalls int   `json:"max_calls"`
}

// CallBudget tracks call depth and total derived call count along a Go context chain.
// Depth is copied per derivation (sibling calls do not affect each other's depth),
// while calls is shared across the synchronous call tree via an atomic counter.
type CallBudget struct {
	Depth    int
	MaxDepth int
	MaxCalls int
	calls    *atomic.Int64
}

// NewCallBudget creates a root CallBudget with depth=0 and calls=0 using the given limits.
func NewCallBudget(limits gate.CallLimits) *CallBudget {
	norm := limits.Normalize()
	return &CallBudget{
		Depth:    0,
		MaxDepth: norm.MaxDepth,
		MaxCalls: norm.MaxCalls,
		calls:    &atomic.Int64{},
	}
}

// CallBudgetFromSnapshot reconstructs a CallBudget from a persisted snapshot.
// Returns nil if snap is nil.
func CallBudgetFromSnapshot(snap *CallBudgetSnapshot) *CallBudget {
	if snap == nil {
		return nil
	}
	c := &atomic.Int64{}
	c.Store(snap.Calls)
	return &CallBudget{
		Depth:    snap.Depth,
		MaxDepth: snap.MaxDepth,
		MaxCalls: snap.MaxCalls,
		calls:    c,
	}
}

// Snapshot serializes the current CallBudget state for crossing async boundaries.
func (b *CallBudget) Snapshot() *CallBudgetSnapshot {
	if b == nil {
		return nil
	}
	return &CallBudgetSnapshot{
		Depth:    b.Depth,
		MaxDepth: b.MaxDepth,
		Calls:    b.Calls(),
		MaxCalls: b.MaxCalls,
	}
}

// Calls returns the current total number of derived calls recorded on this budget.
func (b *CallBudget) Calls() int64 {
	if b == nil || b.calls == nil {
		return 0
	}
	return b.calls.Load()
}

// Tighten returns a derived view of b with tighter (never looser) MaxDepth/MaxCalls
// according to a pipeline's optional overrides.
// Pipeline limits are relative to the current position (remaining depth / remaining calls)
// and are always clamped so they cannot exceed the existing ceiling.
func (b *CallBudget) Tighten(maxDepth, maxCalls *int) *CallBudget {
	if b == nil {
		return nil
	}
	out := &CallBudget{
		Depth:    b.Depth,
		MaxDepth: b.MaxDepth,
		MaxCalls: b.MaxCalls,
		calls:    b.calls,
	}
	if maxDepth != nil && *maxDepth >= 0 {
		candidate := b.Depth + *maxDepth
		if out.MaxDepth == gate.Unlimited || candidate < out.MaxDepth {
			out.MaxDepth = candidate
		}
	}
	if maxCalls != nil && *maxCalls >= 0 {
		candidate := int(b.Calls()) + *maxCalls
		if out.MaxCalls == gate.Unlimited || candidate < out.MaxCalls {
			out.MaxCalls = candidate
		}
	}
	return out
}

// Derive creates a child CallBudget for a nested pipeline or step invocation.
// It checks MaxDepth and MaxCalls, incrementing Depth by 1 (in the child copy)
// and the shared calls counter by 1.
func (b *CallBudget) Derive() (*CallBudget, error) {
	if b == nil {
		return nil, nil
	}
	nextDepth := b.Depth + 1
	if b.MaxDepth >= 0 && nextDepth > b.MaxDepth {
		return nil, fmt.Errorf("%w: max depth %d exceeded", gate.ErrCallLimitExceeded, b.MaxDepth)
	}
	if b.calls == nil {
		b.calls = &atomic.Int64{}
	}
	if b.MaxCalls >= 0 {
		nextCalls := b.calls.Add(1)
		if nextCalls > int64(b.MaxCalls) {
			b.calls.Add(-1)
			return nil, fmt.Errorf("%w: max calls %d exceeded", gate.ErrCallLimitExceeded, b.MaxCalls)
		}
	} else {
		b.calls.Add(1)
	}
	return &CallBudget{
		Depth:    nextDepth,
		MaxDepth: b.MaxDepth,
		MaxCalls: b.MaxCalls,
		calls:    b.calls,
	}, nil
}

type callBudgetKey struct{}

// WithCallBudget attaches a CallBudget to ctx.
func WithCallBudget(ctx context.Context, b *CallBudget) context.Context {
	if b == nil {
		return ctx
	}
	return context.WithValue(ctx, callBudgetKey{}, b)
}

// CallBudgetFromContext retrieves the CallBudget attached to ctx, or nil if absent.
func CallBudgetFromContext(ctx context.Context) *CallBudget {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(callBudgetKey{}).(*CallBudget)
	return b
}

// DeriveCall derives a child context with an incremented CallBudget depth and call count.
// If ctx has no CallBudget attached, ctx is returned unchanged.
func DeriveCall(ctx context.Context) (context.Context, error) {
	b := CallBudgetFromContext(ctx)
	if b == nil {
		return ctx, nil
	}
	child, err := b.Derive()
	if err != nil {
		return nil, err
	}
	return WithCallBudget(ctx, child), nil
}
