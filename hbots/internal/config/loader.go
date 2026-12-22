package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/json"
	"github.com/knadh/koanf/parsers/toml/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/posflag"
	"github.com/knadh/koanf/v2"
	"github.com/spf13/pflag"
)

const (
	// DefaultEnvPrefix is the default environment variable prefix.
	// Use double underscore "__" for nesting (e.g. BOTGATE_HTTP__ADDR=:9090)
	// so single "_" stays part of snake_case field names.
	DefaultEnvPrefix = "BOTGATE_"
)

type extraProvider struct {
	provider koanf.Provider
	parser   koanf.Parser
}

type loadOptions struct {
	filePath       string
	fileOptional   bool
	extraProviders []extraProvider
	envPrefix      string
	envDisabled    bool
	flagSets       []*pflag.FlagSet
	setOverrides   []string
}

// Option configures Load behavior.
type Option func(*loadOptions)

// WithFile configures Layer 2 (config file: .yaml/.yml, .toml, or .json).
// If path is empty, no file is loaded. If non-empty and missing, Load returns an error.
func WithFile(path string) Option {
	return func(o *loadOptions) {
		o.filePath = path
		o.fileOptional = false
	}
}

// WithOptionalFile configures Layer 2, ignoring os.ErrNotExist if the file is absent.
func WithOptionalFile(path string) Option {
	return func(o *loadOptions) {
		o.filePath = path
		o.fileOptional = true
	}
}

// WithProvider registers an additional koanf Provider loaded between the config file
// and environment variables (e.g. an enterprise remote config center).
func WithProvider(p koanf.Provider, parser koanf.Parser) Option {
	return func(o *loadOptions) {
		if p != nil {
			o.extraProviders = append(o.extraProviders, extraProvider{provider: p, parser: parser})
		}
	}
}

// WithEnvPrefix sets the Layer 3 environment variable prefix (defaults to "BOTGATE_").
// Pass "" to disable environment variable loading.
func WithEnvPrefix(prefix string) Option {
	return func(o *loadOptions) {
		if prefix == "" {
			o.envDisabled = true
			return
		}
		o.envDisabled = false
		o.envPrefix = prefix
	}
}

// WithFlagSet binds Layer 4a CLI flags directly via koanf's posflag provider.
// Flag names follow koanf dotted paths (e.g. "http.addr", "engine.db_path").
// Only flags explicitly changed on the command line override lower layers.
func WithFlagSet(fs *pflag.FlagSet) Option {
	return func(o *loadOptions) {
		if fs != nil {
			o.flagSets = append(o.flagSets, fs)
		}
	}
}

// WithSetOverrides applies Layer 4b explicit `--set key=value` overrides at highest priority.
func WithSetOverrides(overrides []string) Option {
	return func(o *loadOptions) {
		o.setOverrides = append(o.setOverrides, overrides...)
	}
}

// Load merges four configuration layers onto defaults and decodes into a typed struct T:
//
//	1. Program defaults (defaults struct)
//	2. Config file (YAML / TOML / JSON) + optional extra providers
//	3. Environment variables (BOTGATE_* with "__" nesting)
//	4. CLI flags (explicitly changed flags via posflag) + `--set key=value` overrides
func Load[T any](defaults T, opts ...Option) (T, error) {
	out := defaults
	cfg := loadOptions{
		envPrefix: DefaultEnvPrefix,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	k := koanf.New(".")

	// Layer 2: Config file
	if cfg.filePath != "" {
		if _, err := os.Stat(cfg.filePath); err != nil {
			if !cfg.fileOptional || !errors.Is(err, os.ErrNotExist) {
				return out, fmt.Errorf("config file %q: %w", cfg.filePath, err)
			}
		} else {
			parser, err := parserForPath(cfg.filePath)
			if err != nil {
				return out, err
			}
			if err := k.Load(file.Provider(cfg.filePath), parser); err != nil {
				return out, fmt.Errorf("load config file %q: %w", cfg.filePath, err)
			}
		}
	}

	// Layer 2.5: Extra custom providers (e.g. enterprise config centers)
	for _, ep := range cfg.extraProviders {
		if err := k.Load(ep.provider, ep.parser); err != nil {
			return out, fmt.Errorf("load custom config provider: %w", err)
		}
	}

	// Layer 3: Environment variables
	if !cfg.envDisabled {
		prefix := cfg.envPrefix
		envProv := env.Provider(".", env.Opt{
			Prefix: prefix,
			TransformFunc: func(k, v string) (string, any) {
				trimmed := strings.TrimPrefix(k, prefix)
				if trimmed == "" {
					return "", nil
				}
				normalized := strings.ReplaceAll(strings.ToLower(trimmed), "__", ".")
				return normalized, v
			},
		})
		if err := k.Load(envProv, nil); err != nil {
			return out, fmt.Errorf("load env vars: %w", err)
		}
	}

	// Layer 4a: CLI flags (only explicitly changed flags, mapped natively by posflag)
	for _, fs := range cfg.flagSets {
		prov := posflag.ProviderWithFlag(fs, ".", k, func(f *pflag.Flag) (string, any) {
			if !f.Changed {
				return "", nil
			}
			return f.Name, posflag.FlagVal(fs, f)
		})
		if err := k.Load(prov, nil); err != nil {
			return out, fmt.Errorf("load cli flags: %w", err)
		}
	}

	// Layer 4b: Explicit `--set key=value` overrides
	if len(cfg.setOverrides) > 0 {
		setMap := make(map[string]any, len(cfg.setOverrides))
		for _, item := range cfg.setOverrides {
			parts := strings.SplitN(item, "=", 2)
			if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
				return out, fmt.Errorf("invalid --set override %q: expected key=value", item)
			}
			setMap[strings.TrimSpace(parts[0])] = parts[1]
		}
		if err := k.Load(confmap.Provider(setMap, "."), nil); err != nil {
			return out, fmt.Errorf("load --set overrides: %w", err)
		}
	}

	if err := k.UnmarshalWithConf("", &out, koanf.UnmarshalConf{
		Tag:           "koanf",
		DecoderConfig: newDecoderConfig(&out),
	}); err != nil {
		return out, fmt.Errorf("decode config: %w", err)
	}
	return out, nil
}

// Decode decodes an arbitrary map/payload (such as a plugin's opaque config block)
// onto defaults using the same struct tags and duration/slice decode hooks as Load.
func Decode[T any](raw any, defaults T) (T, error) {
	out := defaults
	if err := DecodeInto(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}

// DecodeInto decodes raw into target (a pointer to a struct pre-populated with defaults)
// using the same struct tags and duration/slice decode hooks as Load.
func DecodeInto(raw any, target any) error {
	if raw == nil {
		return nil
	}
	dec, err := mapstructure.NewDecoder(newDecoderConfig(target))
	if err != nil {
		return err
	}
	return dec.Decode(raw)
}

func newDecoderConfig(target any) *mapstructure.DecoderConfig {
	return &mapstructure.DecoderConfig{
		TagName:          "koanf",
		WeaklyTypedInput: true,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		),
		Result: target,
	}
}

func parserForPath(path string) (koanf.Parser, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return yaml.Parser(), nil
	case ".toml":
		return toml.Parser(), nil
	case ".json":
		return json.Parser(), nil
	default:
		return nil, fmt.Errorf("unsupported config file extension %q (supported: .yaml, .yml, .toml, .json)", filepath.Ext(path))
	}
}
