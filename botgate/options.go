package botgate

import "github.com/SongZihuan/hbots/botgate/pkg/plugin"

// Option customizes kernel assembly without exposing internal types.
type Option func(*options)

type options struct {
	plugins []plugin.Plugin
	vars    []namedProvider
	secrets []namedProvider
}

type namedProvider struct {
	namespace string
	provider  plugin.ValueProvider
}

// WithPlugin mounts an external plugin that implements the public plugin.Plugin contract.
func WithPlugin(p plugin.Plugin) Option {
	return func(o *options) {
		if p != nil {
			o.plugins = append(o.plugins, p)
		}
	}
}

// WithVarProvider registers a namespaced variable provider implemented with public types.
func WithVarProvider(namespace string, p plugin.ValueProvider) Option {
	return func(o *options) {
		if namespace != "" && p != nil {
			o.vars = append(o.vars, namedProvider{namespace: namespace, provider: p})
		}
	}
}

// WithSecretProvider registers a namespaced secret provider implemented with public types.
// Any type with Get(context.Context, string) (string, error) can be passed here.
func WithSecretProvider(namespace string, p plugin.ValueProvider) Option {
	return func(o *options) {
		if namespace != "" && p != nil {
			o.secrets = append(o.secrets, namedProvider{namespace: namespace, provider: p})
		}
	}
}
