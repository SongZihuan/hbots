package contract

import "context"

// ValueProvider resolves a key from a specific backend.
type ValueProvider interface {
	Get(ctx context.Context, key string) (string, error)
}

// ValueResolver resolves namespaced keys.
type ValueResolver interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}

// SecretLookup resolves a secret key from one backend.
type SecretLookup interface {
	Get(ctx context.Context, key string) (string, error)
}

// NamespacedSecretLookup resolves secrets by namespace and key.
type NamespacedSecretLookup interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}
