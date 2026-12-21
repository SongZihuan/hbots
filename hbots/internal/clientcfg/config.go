// Package clientcfg stores the human-facing HBots client settings under ~/.hbots/.
// It never persists out-of-band execution secrets such as GITHUB_TOKEN.
package clientcfg

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultGatewayURL = "http://127.0.0.1:8080"
	dirMode           = 0o700
	fileMode          = 0o600
)

var forbiddenKeys = []string{"github_token", "notify_signing_secret", "github_webhook_secret"}

// Config is the human client configuration persisted at ~/.hbots/config.yaml.
type Config struct {
	GatewayURL  string `yaml:"gateway_url"`
	AccessToken string `yaml:"access_token"`
	Profile     string `yaml:"profile,omitempty"`
	Subject     string `yaml:"subject,omitempty"`
}

// ResolvePath returns --config, then HBOTS_CONFIG, then ~/.hbots/config.yaml.
func ResolvePath(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	if path := strings.TrimSpace(os.Getenv("HBOTS_CONFIG")); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hbots", "config.yaml"), nil
}

// Load reads a client config, rejecting out-of-band secrets and overly open permissions.
func Load(path string) (Config, error) {
	if err := checkPerms(path); err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if err := rejectForbidden(raw); err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, err
	}
	if strings.TrimSpace(cfg.GatewayURL) == "" {
		cfg.GatewayURL = DefaultGatewayURL
	}
	return cfg, nil
}

// Save writes cfg atomically with directory 0700 and file 0600.
func Save(path string, cfg Config) error {
	if strings.TrimSpace(cfg.GatewayURL) == "" {
		cfg.GatewayURL = DefaultGatewayURL
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := rejectForbidden(raw); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	_, statErr := os.Stat(dir)
	created := os.IsNotExist(statErr)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	if created || filepath.Base(dir) == ".hbots" {
		if err := os.Chmod(dir, dirMode); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(fileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return os.Chmod(path, fileMode)
}

func rejectForbidden(raw []byte) error {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	return walkForbidden(doc)
}

func walkForbidden(v any) error {
	switch node := v.(type) {
	case map[string]any:
		for key, child := range node {
			norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(key), "-", "_"))
			for _, banned := range forbiddenKeys {
				if norm == banned {
					return fmt.Errorf("拒绝写入或读取带外执行密钥字段 %s", key)
				}
			}
			if err := walkForbidden(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range node {
			if err := walkForbidden(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkPerms(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("客户端配置文件权限必须为 0600：%s", path)
	}
	dir := filepath.Dir(path)
	if filepath.Base(dir) != ".hbots" {
		return nil
	}
	dinfo, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if dinfo.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("客户端配置目录权限必须为 0700：%s", dir)
	}
	return nil
}
