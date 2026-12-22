package plugin

import "context"

// SecretLookup resolves a secret key from one backend using only standard library types.
// Downstream secret subsystems can satisfy this interface without importing botgate.
type SecretLookup interface {
	Get(ctx context.Context, key string) (string, error)
}

// NamespacedSecretLookup resolves secrets by namespace and key using only standard library types.
type NamespacedSecretLookup interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}

// BackgroundLoop is a supervised in-process loop that uses only standard library types.
type BackgroundLoop func(ctx context.Context) error

// BackgroundHost registers stdlib background loops without exposing kernel internals.
type BackgroundHost interface {
	AddBackground(name string, fn func(ctx context.Context) error)
}

// EventSink publishes an event using only standard library types.
type EventSink interface {
	Publish(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// EventHandler consumes an event using only standard library types.
type EventHandler interface {
	Handle(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// NotifySink delivers a notification using only standard library types.
// It is signature-compatible with Notifier so existing plugins keep compiling.
type NotifySink interface {
	Notify(ctx context.Context, to, kind string, payload map[string]any) error
}

// AdaptBackground converts a stdlib loop into the plugin Registrar background callback.
// A nil loop becomes a no-op callback so Registrar wrappers cannot panic at runtime.
func AdaptBackground(fn BackgroundLoop) func(ctx context.Context, host Host) error {
	if fn == nil {
		return func(context.Context, Host) error { return nil }
	}
	return func(ctx context.Context, _ Host) error {
		return fn(ctx)
	}
}
