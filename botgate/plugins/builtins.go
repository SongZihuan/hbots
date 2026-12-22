package plugins

import (
	"fmt"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	authbinding "github.com/SongZihuan/hbots/botgate/plugins/auth"
	channelbinding "github.com/SongZihuan/hbots/botgate/plugins/channel"
	cronbinding "github.com/SongZihuan/hbots/botgate/plugins/cron"
	envbinding "github.com/SongZihuan/hbots/botgate/plugins/env"
	githubflowbinding "github.com/SongZihuan/hbots/botgate/plugins/githubflow"
	httpbinding "github.com/SongZihuan/hbots/botgate/plugins/http"
	kvbinding "github.com/SongZihuan/hbots/botgate/plugins/kv"
	notifybinding "github.com/SongZihuan/hbots/botgate/plugins/notify"
	workbinding "github.com/SongZihuan/hbots/botgate/plugins/work"
)

// DecodeFunc decodes a raw plugin config payload into a pointer to a pre-populated default config struct.
type DecodeFunc func(raw map[string]any, target any) error

// BuiltinEntry describes one compiled-in plugin exported by the plugins catalog.
type BuiltinEntry struct {
	Name           string
	DefaultEnabled bool
	Build          func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error)
}

// Builtins returns the ordered catalog of all compiled-in BotGate plugins.
// Adding or removing a builtin plugin only requires editing this catalog—internal/ stays untouched.
func Builtins() []BuiltinEntry {
	return []BuiltinEntry{
		{
			Name:           "auth",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, authbinding.DefaultConfig(), func(c authbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return authbinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "env",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, envbinding.DefaultConfig(), func(c envbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return envbinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "http",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, httpbinding.DefaultConfig(), func(c httpbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return httpbinding.NewWithConfig(c, nil), nil
			},
		},
		{
			Name:           "kv",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, kvbinding.DefaultConfig(), func(c kvbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return kvbinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "work",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, workbinding.DefaultConfig(), func(c workbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return workbinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "cron",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, cronbinding.DefaultConfig(), func(c cronbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return cronbinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "channel",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, channelbinding.DefaultConfig(), func(c channelbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return channelbinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "notify",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, notifybinding.DefaultConfig(), func(c notifybinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return notifybinding.NewWithConfig(c), nil
			},
		},
		{
			Name:           "githubflow",
			DefaultEnabled: true,
			Build: func(raw map[string]any, decode DecodeFunc) (plugin.Plugin, error) {
				c, err := decodeAndValidate(raw, decode, githubflowbinding.DefaultConfig(), func(c githubflowbinding.Config) error { return c.Validate() })
				if err != nil {
					return nil, err
				}
				return githubflowbinding.NewWithConfig(c, nil), nil
			},
		},
	}
}

// Assemble applies catalog-level cross-plugin bindings after plugins are loaded.
// PluginHost itself does not inspect or wire business contracts.
func Assemble(loaded []plugin.Plugin) {
	var notifier plugin.Notifier
	for _, p := range loaded {
		if provider, ok := p.(plugin.NotifierProvider); ok && provider != nil {
			if n := provider.Notifier(); n != nil {
				notifier = n
				break
			}
		}
	}
	if notifier == nil {
		return
	}
	for _, p := range loaded {
		if consumer, ok := p.(plugin.NotifierConsumer); ok && consumer != nil {
			consumer.SetNotifier(notifier)
		}
	}
}

func decodeAndValidate[T any](raw map[string]any, decode DecodeFunc, defaults T, validate func(T) error) (T, error) {
	out := defaults
	if raw != nil && decode != nil {
		if err := decode(raw, &out); err != nil {
			return out, fmt.Errorf("invalid config: %w", err)
		}
	}
	if validate != nil {
		if err := validate(out); err != nil {
			return out, fmt.Errorf("invalid config: %w", err)
		}
	}
	return out, nil
}
