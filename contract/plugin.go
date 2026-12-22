package contract

import "context"

// Host is the plugin-facing handle provided after boot.
type Host interface{}

// Registrar lets a Plugin register Steps, providers, or background workers.
type Registrar interface {
	Host() Host
	RegisterStep(exec StepExecutor)
	RegisterVarProvider(namespace string, p ValueProvider)
	RegisterSecretProvider(namespace string, p ValueProvider)
	AddBackground(name string, fn func(ctx context.Context, host Host) error)
}

// Plugin is a pluggable capability module.
type Plugin interface {
	Name() string
	Register(r Registrar) error
}

// BackgroundLoop is a supervised in-process loop.
type BackgroundLoop func(ctx context.Context) error

// BackgroundHost registers stdlib background loops.
type BackgroundHost interface {
	AddBackground(name string, fn func(ctx context.Context) error)
}

// EventSink publishes an event.
type EventSink interface {
	Publish(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// EventHandler consumes an event.
type EventHandler interface {
	Handle(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// NotifySink delivers a notification.
type NotifySink interface {
	Notify(ctx context.Context, to, kind string, payload map[string]any) error
}

// Notifier is the in-process notify delivery contract.
type Notifier interface {
	Notify(ctx context.Context, to, kind string, payload map[string]any) error
}

// NotifierProvider is implemented by the notify plugin.
type NotifierProvider interface {
	Notifier() Notifier
}

// NotifierConsumer is implemented by plugins that emit notify events.
type NotifierConsumer interface {
	SetNotifier(Notifier)
}

// AdaptBackground converts a stdlib loop into a Registrar background callback.
// A nil loop becomes a no-op so wrappers cannot panic at runtime.
func AdaptBackground(fn BackgroundLoop) func(ctx context.Context, host Host) error {
	if fn == nil {
		return func(context.Context, Host) error { return nil }
	}
	return func(ctx context.Context, _ Host) error { return fn(ctx) }
}
