package value

import (
	"context"
	"fmt"
	"sync"

	"github.com/SongZihuan/hbots/contract"
)

const (
	// RunNamespace 是单次运行私有变量与密钥（vars.runner、secrets.runner）的保留命名空间。
	RunNamespace = "runner"
	// SysNamespace 是只读运行元数据的保留命名空间。
	SysNamespace = "sys"
)

// Registry 维护命名空间到 contract.ValueProvider 的映射（例如 "env"、"op"、"vault"），
// 并实现 contract.ValueResolver 接口。
type Registry struct {
	defaultNS string
	mu        sync.RWMutex
	providers map[string]contract.ValueProvider
}

var _ contract.ValueResolver = (*Registry)(nil)

// NewRegistry 创建使用指定默认命名空间的取值注册表；defaultNamespace 为空时默认使用 "env"。
func NewRegistry(defaultNamespace string) *Registry {
	if defaultNamespace == "" {
		defaultNamespace = "env"
	}
	return &Registry{
		defaultNS: defaultNamespace,
		providers: make(map[string]contract.ValueProvider),
	}
}

// Register 注册指定命名空间的值提供器。namespace 为空或 p 为 nil 时忽略。
func (r *Registry) Register(namespace string, p contract.ValueProvider) {
	if namespace == "" || p == nil {
		return
	}
	r.mu.Lock()
	r.providers[namespace] = p
	r.mu.Unlock()
}

// Get 按命名空间与键读取值；namespace 为空时使用默认命名空间。
func (r *Registry) Get(ctx context.Context, namespace, key string) (string, error) {
	ns := namespace
	if ns == "" {
		ns = r.defaultNS
	}
	r.mu.RLock()
	p, ok := r.providers[ns]
	r.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("provider %q not mounted (key %q)", ns, key)
	}
	return p.Get(ctx, key)
}
