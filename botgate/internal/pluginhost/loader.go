package pluginhost

import (
	"fmt"
	"sort"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Factory constructs a Plugin instance from its opaque config payload.
// Config decoding and validation belong inside each plugin's factory.
type Factory func(rawConfig map[string]any) (plugin.Plugin, error)

// BuiltinEntry describes one compiled-in plugin registered in the host Registry.
type BuiltinEntry struct {
	Name           string
	DefaultEnabled bool
	Factory        Factory
}

// Registry holds compiled-in plugin factories and loads enabled plugins
// in deterministic order according to configured Specs.
type Registry struct {
	order   []string
	entries map[string]BuiltinEntry
}

// NewRegistry creates an empty builtin plugin Registry.
func NewRegistry() *Registry {
	return &Registry{
		entries: make(map[string]BuiltinEntry),
	}
}

// Register adds a compiled-in plugin factory to the Registry.
// defaultEnabled controls whether the plugin is loaded when `plugins.<name>.enabled` is omitted.
func (r *Registry) Register(name string, defaultEnabled bool, fn Factory) {
	if name == "" || fn == nil {
		return
	}
	if _, exists := r.entries[name]; !exists {
		r.order = append(r.order, name)
	}
	r.entries[name] = BuiltinEntry{
		Name:           name,
		DefaultEnabled: defaultEnabled,
		Factory:        fn,
	}
}

// Load instantiates all enabled plugins according to specs.
// Any unknown plugin name present in specs fails fast so config typos are caught at startup.
func (r *Registry) Load(specs map[string]Spec) ([]plugin.Plugin, error) {
	if len(specs) > 0 {
		unknown := make([]string, 0)
		for name := range specs {
			if _, ok := r.entries[name]; !ok {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return nil, fmt.Errorf("unknown plugin(s) in config: %v", unknown)
		}
	}

	loaded := make([]plugin.Plugin, 0, len(r.order))
	for _, name := range r.order {
		entry := r.entries[name]
		spec, configured := specs[name]

		enabled := entry.DefaultEnabled
		if configured && spec.Enabled != nil {
			enabled = *spec.Enabled
		}
		if !enabled {
			continue
		}

		p, err := entry.Factory(spec.Config)
		if err != nil {
			return nil, fmt.Errorf("plugin %q: %w", name, err)
		}
		if p != nil {
			loaded = append(loaded, p)
		}
	}
	return loaded, nil
}
