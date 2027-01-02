package contract

import "context"

// ValueProvider 从特定后端按键解析值。
type ValueProvider interface {
	Get(ctx context.Context, key string) (string, error)
}

// ValueResolver 按命名空间与键名解析值。
type ValueResolver interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}

// SecretLookup 从单个后端按键解析密钥。
type SecretLookup interface {
	Get(ctx context.Context, key string) (string, error)
}

// NamespacedSecretLookup 按命名空间与键名解析密钥。
type NamespacedSecretLookup interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}
