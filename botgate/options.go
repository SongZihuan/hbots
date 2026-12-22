package botgate

import "github.com/SongZihuan/hbots/botgate/pkg/plugin"

// Option customizes kernel assembly without exposing internal types.
type Option func(*options)

type options struct {
	plugins []plugin.Plugin
}

// WithPlugin mounts an external plugin that implements the public plugin.Plugin contract.
// Var and secret providers are registered by the plugin through Registrar.
func WithPlugin(p plugin.Plugin) Option {
	return func(o *options) {
		if p != nil {
			o.plugins = append(o.plugins, p)
		}
	}
}
