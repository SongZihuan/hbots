package pluginhost

import (
	"fmt"
	"sort"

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

func decodePayload(raw map[string]any, target any) error {
	return config.DecodeInto(raw, target)
}

// CoreSteps are always available regardless of plugin configuration.
func CoreSteps() []string {
	return []string{"log", "sys.list_pipelines", "sys.emit_event"}
}

// EnabledSteps returns the static step catalog for plugins enabled by specs.
// It does not instantiate plugins or open databases, so it is safe for offline validation.
func EnabledSteps(specs map[string]Spec) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	for _, step := range CoreSteps() {
		out[step] = struct{}{}
	}

	entries := plugins.Builtins()
	known := make(map[string]plugins.BuiltinEntry, len(entries))
	for _, entry := range entries {
		known[entry.Name] = entry
	}
	if len(specs) > 0 {
		unknown := make([]string, 0)
		for name := range specs {
			if _, ok := known[name]; !ok {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return nil, fmt.Errorf("配置中存在未知插件: %v", unknown)
		}
	}

	for _, entry := range entries {
		spec, configured := specs[entry.Name]
		enabled := entry.DefaultEnabled
		if configured && spec.Enabled != nil {
			enabled = *spec.Enabled
		}
		if !enabled {
			continue
		}
		for _, step := range entry.Steps {
			out[step] = struct{}{}
		}
	}
	return out, nil
}
