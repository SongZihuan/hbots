package botgate

import "github.com/SongZihuan/hbots/contract"

// Option customizes kernel assembly without exposing internal types.
type Option func(*options)

type options struct {
	plugins            []contract.Plugin
	subPipelineSecrets func(string, map[string]any, string, map[string]any, map[string]string) (map[string]string, error)
}

// WithPlugin mounts a contract.Plugin into the kernel.
func WithPlugin(p contract.Plugin) Option {
	return func(o *options) {
		if p != nil {
			o.plugins = append(o.plugins, p)
		}
	}
}

// WithSubPipelineSecrets rewrites forwarded secrets on nested sub-pipeline calls.
func WithSubPipelineSecrets(fn func(string, map[string]any, string, map[string]any, map[string]string) (map[string]string, error)) Option {
	return func(o *options) { o.subPipelineSecrets = fn }
}
