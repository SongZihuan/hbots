package core

import (
	"context"
	"fmt"
	"sync"

	"github.com/SongZihuan/hbots/contract"
)

// ProviderRegistry maps namespace -> contract.ValueProvider (e.g. "env", "op", "vault")
// and implements contract.ValueResolver.
type ProviderRegistry struct {
	defaultNS string
	mu        sync.RWMutex
	providers map[string]contract.ValueProvider
}

var _ contract.ValueResolver = (*ProviderRegistry)(nil)

func NewProviderRegistry(defaultNamespace string) *ProviderRegistry {
	if defaultNamespace == "" {
		defaultNamespace = "env"
	}
	return &ProviderRegistry{
		defaultNS: defaultNamespace,
		providers: make(map[string]contract.ValueProvider),
	}
}

func (r *ProviderRegistry) Register(namespace string, p contract.ValueProvider) {
	if namespace == "" || p == nil {
		return
	}
	r.mu.Lock()
	r.providers[namespace] = p
	r.mu.Unlock()
}

func (r *ProviderRegistry) Get(ctx context.Context, namespace, key string) (string, error) {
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
