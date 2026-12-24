// Package config stores the human-facing HBots client settings under ~/.hbots/.
// It never persists out-of-band execution secrets such as GITHUB_TOKEN.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultGatewayURL = "http://127.0.0.1:8080"
	dirMode           = 0o700
	fileMode          = 0o600
)

var forbiddenKeys = []string{"github_token", "notify_signing_secret", "github_webhook_secret"}

// Config is the shared human/ops client configuration persisted at ~/.hbots/config.yaml.
type Config struct {
	GatewayURL  string `yaml:"gateway_url,omitempty"`
	AccessToken string `yaml:"access_token,omitempty"`
	OpsURL      string `yaml:"ops_url,omitempty"`
	OpsToken    string `yaml:"ops_token,omitempty"`
	Profile     string `yaml:"profile,omitempty"`
	Subject     string `yaml:"subject,omitempty"`
}

// ResolveOps resolves config path, Ops URL, and Ops Token with priority: flag > env > config file.
func ResolveOps(configFlag, urlFlag, tokenFlag string) (string, string, string, error) {
	path, cfg, err := resolveAndLoadOptional(configFlag)
	if err != nil {
		return "", "", "", err
	}
	opsURL := strings.TrimRight(firstNonEmpty(urlFlag, os.Getenv("HBOTS_OPS_URL"), cfg.OpsURL, cfg.GatewayURL, DefaultGatewayURL), "/")
	return path, opsURL, firstNonEmpty(tokenFlag, os.Getenv("HBOTS_OPS_TOKEN"), cfg.OpsToken), nil
}

// ResolveClient resolves config path, server URL, and user access token with priority: flag > env > config file.
func ResolveClient(configFlag, urlFlag, tokenFlag string) (string, string, string, error) {
	path, cfg, err := resolveAndLoadOptional(configFlag)
	if err != nil {
		return "", "", "", err
	}
	serverURL := strings.TrimRight(firstNonEmpty(urlFlag, os.Getenv("HBOTS_URL"), os.Getenv("BOTGATE_URL"), cfg.GatewayURL, DefaultGatewayURL), "/")
	return path, serverURL, firstNonEmpty(tokenFlag, os.Getenv("HBOTS_TOKEN"), os.Getenv("BOTGATE_TOKEN"), cfg.AccessToken), nil
}

func resolveAndLoadOptional(configFlag string) (string, Config, error) {
	path, err := ResolvePath(configFlag)
	if err != nil {
		return "", Config{}, fmt.Errorf("解析客户端配置路径失败：%w", err)
	}
	path, err = normalizeConfigPath(path)
	if err != nil {
		return "", Config{}, fmt.Errorf("解析客户端配置路径失败：%w", err)
	}
	cfg, err := loadOptional(path)
	if err != nil {
		return "", Config{}, fmt.Errorf("读取客户端配置失败：%w", err)
	}
	return path, cfg, nil
}

func normalizeConfigPath(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", fmt.Errorf("客户端配置路径不能为空")
	}
	if os.IsPathSeparator(trimmed[len(trimmed)-1]) {
		return "", fmt.Errorf("客户端配置路径不能是目录：%s", trimmed)
	}
	lastSep := strings.LastIndexFunc(trimmed, func(r rune) bool {
		return r <= 0x7f && os.IsPathSeparator(uint8(r))
	})
	rawBase := trimmed[lastSep+1:]
	if rawBase == "." || rawBase == ".." {
		return "", fmt.Errorf("客户端配置路径不能是目录：%s", trimmed)
	}
	clean := filepath.Clean(trimmed)
	base := filepath.Base(clean)
	if clean == "." || clean == ".." || base == "." || base == ".." || base == "" || os.IsPathSeparator(base[len(base)-1]) || (filepath.VolumeName(clean) != "" && clean == filepath.VolumeName(clean)) {
		return "", fmt.Errorf("客户端配置路径不能是目录：%s", trimmed)
	}
	return clean, nil
}

// CheckWritable verifies that path can be parsed (if it already exists) and
// that its parent directory can be created and written to before consuming
// one-time credentials such as pairing codes.
func CheckWritable(path string) error {
	cleanPath, err := normalizeConfigPath(path)
	if err != nil {
		return err
	}
	if info, err := os.Stat(cleanPath); err == nil {
		if info.IsDir() {
			return fmt.Errorf("客户端配置路径不能是目录：%s", cleanPath)
		}
		if _, err := Load(cleanPath); err != nil {
			return fmt.Errorf("读取已有客户端配置失败：%w", err)
		}
		f, err := os.OpenFile(cleanPath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return fmt.Errorf("客户端配置文件不可写：%w", err)
		}
		_ = f.Close()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查客户端配置文件失败：%w", err)
	}

	dir := filepath.Dir(cleanPath)
	missing, err := missingAncestors(dir)
	if err != nil {
		return err
	}
	var created []string
	defer func() {
		for i := len(created) - 1; i >= 0; i-- {
			_ = os.Remove(created[i])
		}
	}()
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], dirMode); err != nil {
			return fmt.Errorf("创建客户端配置目录失败：%w", err)
		}
		created = append(created, missing[i])
	}

	tmp, err := os.CreateTemp(dir, ".config-check-*.tmp")
	if err != nil {
		return fmt.Errorf("客户端配置目录不可写：%w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(fileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("设置客户端配置临时文件权限失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭客户端配置临时文件失败：%w", err)
	}
	return nil
}

func missingAncestors(dir string) ([]string, error) {
	var missing []string
	cur := filepath.Clean(dir)
	for {
		linfo, err := os.Lstat(cur)
		if err == nil {
			if linfo.Mode()&os.ModeSymlink != 0 {
				sinfo, serr := os.Stat(cur)
				if serr != nil {
					if os.IsNotExist(serr) {
						return nil, fmt.Errorf("客户端配置父目录是悬空符号链接：%s", cur)
					}
					return nil, fmt.Errorf("检查客户端配置目录失败：%w", serr)
				}
				if !sinfo.IsDir() {
					return nil, fmt.Errorf("客户端配置父路径不是目录：%s", cur)
				}
				return missing, nil
			}
			if !linfo.IsDir() {
				return nil, fmt.Errorf("客户端配置父路径不是目录：%s", cur)
			}
			return missing, nil
		}
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("检查客户端配置目录失败：%w", err)
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			return missing, nil
		}
		cur = parent
	}
}

// SaveOps updates ops_url and ops_token atomically while preserving existing client fields.
func SaveOps(path, opsURL, opsToken string) error {
	cfg, err := loadOptional(path)
	if err != nil {
		return fmt.Errorf("读取已有客户端配置失败：%w", err)
	}
	cfg.OpsURL, cfg.OpsToken = strings.TrimRight(strings.TrimSpace(opsURL), "/"), strings.TrimSpace(opsToken)
	return Save(path, cfg)
}

// SaveClient updates gateway_url and access_token atomically while preserving ops and other fields.
func SaveClient(path, serverURL, accessToken string) error {
	cfg, err := loadOptional(path)
	if err != nil {
		return fmt.Errorf("读取已有客户端配置失败：%w", err)
	}
	cfg.GatewayURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	cfg.AccessToken = strings.TrimSpace(accessToken)
	return Save(path, cfg)
}

// ClearClient clears the persisted user access_token while preserving ops and other fields (mode 0600).
func ClearClient(path string) (bool, error) {
	cleanPath, err := normalizeConfigPath(path)
	if err != nil {
		return false, err
	}
	cfg, err := Load(cleanPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("读取已有客户端配置失败：%w", err)
	}
	if strings.TrimSpace(cfg.AccessToken) == "" {
		return false, nil
	}
	if err := CheckWritable(cleanPath); err != nil {
		return false, err
	}
	cfg.AccessToken = ""
	if err := Save(cleanPath, cfg); err != nil {
		return false, err
	}
	return true, nil
}

func loadOptional(path string) (Config, error) {
	cfg, err := Load(path)
	if os.IsNotExist(err) {
		return Config{}, nil
	}
	return cfg, err
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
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
	cleanPath, err := normalizeConfigPath(path)
	if err != nil {
		return Config{}, err
	}
	if err := checkPerms(cleanPath); err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(cleanPath)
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
	cleanPath, err := normalizeConfigPath(path)
	if err != nil {
		return err
	}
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
	dir := filepath.Dir(cleanPath)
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
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, cleanPath); err != nil {
		return err
	}
	return os.Chmod(cleanPath, fileMode)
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

func shouldCheckPOSIXPerms(goos string) bool {
	return goos != "windows"
}

func checkPerms(path string) error {
	return checkPermsForOS(path, runtime.GOOS)
}

func checkPermsForOS(path, goos string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("客户端配置路径不能是目录：%s", path)
	}
	if !shouldCheckPOSIXPerms(goos) {
		return nil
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
