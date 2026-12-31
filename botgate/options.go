package botgate

import "github.com/SongZihuan/hbots/contract"

// Option customizes kernel assembly without exposing internal types.
type Option func(*options)

type options struct {
	plugins []contract.Plugin
}

// WithPlugin mounts a contract.Plugin into the kernel.
func WithPlugin(p contract.Plugin) Option {
	return func(o *options) {
		if p != nil {
			o.plugins = append(o.plugins, p)
		}
	}
}
