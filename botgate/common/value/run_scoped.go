package value

import (
	"context"
	"fmt"
	"sync"

	"github.com/SongZihuan/hbots/contract"
)

// RunScoped 在单次运行内维护 runner 命名空间的值映射，
// 查询其他命名空间时回退到底层全局 ValueResolver。
type RunScoped struct {
	mu       sync.RWMutex
	local    map[string]string
	fallback contract.ValueResolver
}

// NewRunScoped 基于 fallback 与可选的初始 runner 值拷贝创建 RunScoped。
func NewRunScoped(fallback contract.ValueResolver, initial map[string]string) *RunScoped {
	cp := make(map[string]string, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &RunScoped{
		local:    cp,
		fallback: fallback,
	}
}

// Set 在当前运行的 runner 命名空间中写入键值。
func (r *RunScoped) Set(key, value string) {
	r.mu.Lock()
	r.local[key] = value
	r.mu.Unlock()
}

// Snapshot 返回当前运行 runner 命名空间值的浅拷贝；为空时返回 nil。
func (r *RunScoped) Snapshot() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.local) == 0 {
		return nil
	}
	out := make(map[string]string, len(r.local))
	for k, v := range r.local {
		out[k] = v
	}
	return out
}

// Get 读取值：namespace 为 "runner" 时仅查当前运行映射且不回退；其余命名空间回退到 fallback。
func (r *RunScoped) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace == RunNamespace {
		r.mu.RLock()
		val, ok := r.local[key]
		r.mu.RUnlock()
		if !ok {
			return "", fmt.Errorf("runner %q not set", key)
		}
		return val, nil
	}
	if r.fallback == nil {
		return "", fmt.Errorf("value provider not configured for namespace %q", namespace)
	}
	return r.fallback.Get(ctx, namespace, key)
}
