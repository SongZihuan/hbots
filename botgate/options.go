package botgate

import (
	"fmt"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	"github.com/SongZihuan/hbots/contract"
)

// Option customizes kernel assembly without exposing internal types.
type Option func(*options)

type options struct {
	plugins []plugin.Plugin
	err     error
}

// WithPlugin mounts a plugin.Plugin or a contract.Plugin.
// contract.Plugin values are adapted inside botgate so callers do not bridge them.
func WithPlugin(p any) Option {
	return func(o *options) {
		if p == nil || o.err != nil {
			return
		}
		switch v := p.(type) {
		case plugin.Plugin:
			o.plugins = append(o.plugins, v)
		case contract.Plugin:
			o.plugins = append(o.plugins, adaptContractPlugin(v))
		default:
			o.err = fmt.Errorf("plugin must implement plugin.Plugin or contract.Plugin")
		}
	}
}
