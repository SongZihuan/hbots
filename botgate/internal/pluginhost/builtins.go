package pluginhost

import (
	"github.com/SongZihuan/hbots/botgate/internal/config"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	"github.com/SongZihuan/hbots/botgate/plugins"
)

// DefaultRegistry builds a Registry populated from the plugins catalog.
// internal/pluginhost only imports the top-level plugins catalog package, never individual plugins/*.
func DefaultRegistry() *Registry {
	reg := NewRegistry()
	for _, entry := range plugins.Builtins() {
		e := entry
		reg.Register(e.Name, e.DefaultEnabled, func(raw map[string]any) (plugin.Plugin, error) {
			return e.Build(raw, decodePayload)
		})
	}
	return reg
}

// LoadBuiltins instantiates enabled catalog plugins and then asks the plugins
// catalog to bind cross-plugin contracts. Mount itself stays free of business wiring.
func LoadBuiltins(specs map[string]Spec) ([]plugin.Plugin, error) {
	loaded, err := DefaultRegistry().Load(specs)
	if err != nil {
		return nil, err
	}
	plugins.Assemble(loaded)
	return loaded, nil
}

func decodePayload(raw map[string]any, target any) error {
	return config.DecodeInto(raw, target)
}
