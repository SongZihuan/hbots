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
	// DefaultEnvPrefix 是默认环境变量前缀；使用双下划线 "__" 表示嵌套层级（如 BOTGATE_HTTP__ADDR=:9090），
	// 以便单个下划线保留在 snake_case 字段名中。
	DefaultEnvPrefix = "BOTGATE_"
)

// extraProvider 封装附加的自定义 koanf 配置源及其解析器。
type extraProvider struct {
	provider koanf.Provider
	parser   koanf.Parser
}

// loadOptions 聚合 [Load] 的全部配置加载选项。
type loadOptions struct {
	filePath       string
	fileOptional   bool
	extraProviders []extraProvider
	envPrefix      string
	envDisabled    bool
	flagSets       []*pflag.FlagSet
	setOverrides   []string
}

// Option 配置 [Load] 的行为。
type Option func(*loadOptions)

// WithFile 配置第 2 层配置文件（.yaml/.yml、.toml 或 .json）；
// path 为空时不加载文件，非空但文件缺失时返回错误。
func WithFile(path string) Option {
	return func(o *loadOptions) {
		o.filePath = path
		o.fileOptional = false
	}
}

// WithOptionalFile 配置第 2 层配置文件，并在文件不存在时忽略 os.ErrNotExist。
func WithOptionalFile(path string) Option {
	return func(o *loadOptions) {
		o.filePath = path
		o.fileOptional = true
	}
}

// WithProvider 注册位于配置文件与环境变量之间的额外 koanf 配置源（如远端配置中心）。
func WithProvider(p koanf.Provider, parser koanf.Parser) Option {
	return func(o *loadOptions) {
		if p != nil {
			o.extraProviders = append(o.extraProviders, extraProvider{provider: p, parser: parser})
		}
	}
}

// WithEnvPrefix 设置第 3 层环境变量前缀（默认 "BOTGATE_"）；传空串则禁用环境变量加载。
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

// WithFlagSet 通过 koanf 的 posflag 提供者绑定第 4a 层 CLI 标志；仅显式修改过的标志会覆盖下层配置。
func WithFlagSet(fs *pflag.FlagSet) Option {
	return func(o *loadOptions) {
		if fs != nil {
			o.flagSets = append(o.flagSets, fs)
		}
	}
}

// WithSetOverrides 应用最高优先级的第 4b 层 `--set key=value` 显式覆写。
func WithSetOverrides(overrides []string) Option {
	return func(o *loadOptions) {
		o.setOverrides = append(o.setOverrides, overrides...)
	}
}

// Load 按四层优先级合并配置并解码到结构体 T：
//  1. 程序默认值（defaults）
//  2. 配置文件（YAML / TOML / JSON）与可选附加配置源
//  3. 环境变量（BOTGATE_*，使用 "__" 表示嵌套）
//  4. CLI 标志（经 posflag 仅取显式修改项）与 `--set key=value` 覆写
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

	// 第 2 层：配置文件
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

	// 第 2.5 层：附加自定义配置源（如企业配置中心）
	for _, ep := range cfg.extraProviders {
		if err := k.Load(ep.provider, ep.parser); err != nil {
			return out, fmt.Errorf("load custom config provider: %w", err)
		}
	}

	// 第 3 层：环境变量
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

	// 第 4a 层：CLI 标志（仅取显式修改过的标志）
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

	// 第 4b 层：显式 `--set key=value` 覆写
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

// Decode 使用与 [Load] 相同的标签与解码钩子，将任意载荷解码到 defaults 副本中。
func Decode[T any](raw any, defaults T) (T, error) {
	out := defaults
	if err := DecodeInto(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}

// DecodeInto 使用与 [Load] 相同的标签与解码钩子，将 raw 解码到目标结构体指针 target。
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

// newDecoderConfig 构造支持 time.Duration 与逗号分隔切片的 mapstructure 解码配置。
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

// parserForPath 根据配置文件扩展名选择对应的 koanf 解析器。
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
