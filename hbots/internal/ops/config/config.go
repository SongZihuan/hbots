package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

// 管理员客户端默认地址、文件名、环境变量与严格文件权限常量。
const (
	// DefaultOpsURL 是未指定 Ops 地址时使用的默认地址。
	DefaultOpsURL = "http://127.0.0.1:8080"
	// DefaultFileName 是管理员客户端默认配置文件名。
	DefaultFileName = "ops.yaml"
	// EnvConfigPath 指定管理员客户端配置文件路径的环境变量名。
	EnvConfigPath = "HBOTS_OPS_CONFIG"
	// EnvOpsURL 指定服务端 Ops 地址的环境变量名。
	EnvOpsURL = "HBOTS_OPS_URL"
	// EnvOpsToken 指定管理员 Ops 令牌的环境变量名。
	EnvOpsToken = "HBOTS_OPS_TOKEN"

	dirMode  = 0o700
	fileMode = 0o600
)

// forbiddenKeys 列出禁止出现在管理员配置文件中的带外执行密钥字段。
var forbiddenKeys = []string{"github_token", "notify_signing_secret", "github_webhook_secret"}

// Config 是持久化在 ~/.hbots/ops.yaml 的管理员客户端独立配置。
type Config struct {
	// OpsURL 是服务端 Ops HTTP 控制面基础地址。
	OpsURL string `yaml:"ops_url,omitempty"`
	// OpsToken 是管理员 Bearer 令牌。
	OpsToken string `yaml:"ops_token,omitempty"`
}

// ResolvePath 按 --config > HBOTS_OPS_CONFIG > ~/.hbots/ops.yaml 解析配置文件路径。
func ResolvePath(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	if path := strings.TrimSpace(os.Getenv(EnvConfigPath)); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hbots", DefaultFileName), nil
}

// Resolve 按“命令行参数 > 环境变量 > ops.yaml > 默认地址”解析 Ops 路径、地址与管理员令牌。
func Resolve(configFlag, urlFlag, tokenFlag string) (path, opsURL, opsToken string, err error) {
	path, err = ResolvePath(configFlag)
	if err != nil {
		return "", "", "", fmt.Errorf("解析管理员配置路径失败：%w", err)
	}
	path, err = normalizeConfigPath(path)
	if err != nil {
		return "", "", "", fmt.Errorf("解析管理员配置路径失败：%w", err)
	}
	cfg, err := loadOptional(path)
	if err != nil {
		return "", "", "", fmt.Errorf("读取管理员配置失败：%w", err)
	}
	opsURL = strings.TrimRight(firstNonEmpty(urlFlag, os.Getenv(EnvOpsURL), cfg.OpsURL, DefaultOpsURL), "/")
	opsToken = firstNonEmpty(tokenFlag, os.Getenv(EnvOpsToken), cfg.OpsToken)
	return path, opsURL, opsToken, nil
}

// CheckWritable 在消费一次性配对码前预检配置路径合法性、已有内容可解析性以及父目录可写性。
func CheckWritable(path string) error {
	cleanPath, err := normalizeConfigPath(path)
	if err != nil {
		return err
	}
	if info, err := os.Stat(cleanPath); err == nil {
		if info.IsDir() {
			return fmt.Errorf("管理员配置路径不能是目录：%s", cleanPath)
		}
		if _, err := Load(cleanPath); err != nil {
			return fmt.Errorf("读取已有管理员配置失败：%w", err)
		}
		f, err := os.OpenFile(cleanPath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return fmt.Errorf("管理员配置文件不可写：%w", err)
		}
		_ = f.Close()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查管理员配置文件失败：%w", err)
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
			return fmt.Errorf("创建管理员配置目录失败：%w", err)
		}
		created = append(created, missing[i])
	}

	tmp, err := os.CreateTemp(dir, ".ops-config-check-*.tmp")
	if err != nil {
		return fmt.Errorf("管理员配置目录不可写：%w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(fileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("设置管理员配置临时文件权限失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭管理员配置临时文件失败：%w", err)
	}
	return nil
}

// SaveOps 以原子方式更新 ops_url 与 ops_token 并确保权限为 0600。
func SaveOps(path, opsURL, opsToken string) error {
	cfg, err := loadOptional(path)
	if err != nil {
		return fmt.Errorf("读取已有管理员配置失败：%w", err)
	}
	cfg.OpsURL = strings.TrimRight(strings.TrimSpace(opsURL), "/")
	cfg.OpsToken = strings.TrimSpace(opsToken)
	return Save(path, cfg)
}

// Load 读取并校验管理员配置文件，拒绝带外执行密钥与过宽权限。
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
	return cfg, nil
}

// Save 将 cfg 原子写入 path，强制新目录或 .hbots 目录为 0700、文件为 0600。
func Save(path string, cfg Config) error {
	cleanPath, err := normalizeConfigPath(path)
	if err != nil {
		return err
	}
	cfg.OpsURL = strings.TrimRight(strings.TrimSpace(cfg.OpsURL), "/")
	cfg.OpsToken = strings.TrimSpace(cfg.OpsToken)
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
	tmp, err := os.CreateTemp(dir, ".ops-config-*.tmp")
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

// loadOptional 读取管理员配置文件；文件不存在时返回零值配置。
func loadOptional(path string) (Config, error) {
	cfg, err := Load(path)
	if os.IsNotExist(err) {
		return Config{}, nil
	}
	return cfg, err
}

// normalizeConfigPath 校验并规范化管理员配置文件路径，拒绝目录形式。
func normalizeConfigPath(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", fmt.Errorf("管理员配置路径不能为空")
	}
	if os.IsPathSeparator(trimmed[len(trimmed)-1]) {
		return "", fmt.Errorf("管理员配置路径不能是目录：%s", trimmed)
	}
	lastSep := strings.LastIndexFunc(trimmed, func(r rune) bool {
		return r <= 0x7f && os.IsPathSeparator(uint8(r))
	})
	rawBase := trimmed[lastSep+1:]
	if rawBase == "." || rawBase == ".." {
		return "", fmt.Errorf("管理员配置路径不能是目录：%s", trimmed)
	}
	clean := filepath.Clean(trimmed)
	base := filepath.Base(clean)
	if clean == "." || clean == ".." || base == "." || base == ".." || base == "" || os.IsPathSeparator(base[len(base)-1]) || (filepath.VolumeName(clean) != "" && clean == filepath.VolumeName(clean)) {
		return "", fmt.Errorf("管理员配置路径不能是目录：%s", trimmed)
	}
	return clean, nil
}

// missingAncestors 自底向上收集尚未创建的父目录路径。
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
						return nil, fmt.Errorf("管理员配置父目录是悬空符号链接：%s", cur)
					}
					return nil, fmt.Errorf("检查管理员配置目录失败：%w", serr)
				}
				if !sinfo.IsDir() {
					return nil, fmt.Errorf("管理员配置父路径不是目录：%s", cur)
				}
				return missing, nil
			}
			if !linfo.IsDir() {
				return nil, fmt.Errorf("管理员配置父路径不是目录：%s", cur)
			}
			return missing, nil
		}
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("检查管理员配置目录失败：%w", err)
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			return missing, nil
		}
		cur = parent
	}
}

// rejectForbidden 解析 YAML 内容并拒绝任何带外执行密钥字段。
func rejectForbidden(raw []byte) error {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	return walkForbidden(doc)
}

// walkForbidden 递归遍历 YAML 文档节点以检测禁用键名。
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

// checkPerms 在非 Windows 平台上校验配置文件（0600）与 .hbots 目录（0700）权限。
func checkPerms(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("管理员配置路径不能是目录：%s", path)
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("管理员配置文件权限必须为 0600：%s", path)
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
		return fmt.Errorf("管理员配置目录权限必须为 0700：%s", dir)
	}
	return nil
}

// firstNonEmpty 返回参数列表中首个去除空白后非空的字符串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
