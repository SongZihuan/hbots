package config

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/hook"
)

// versionMu 保护服务端版本号读写；buildVersion 默认为 "0.0.0-dev"。
var (
	versionMu    sync.RWMutex
	buildVersion = "0.0.0-dev"
)

// Version 返回当前服务端构建版本号。
func Version() string {
	versionMu.RLock()
	defer versionMu.RUnlock()
	return buildVersion
}

// SetVersion 更新当前服务端构建版本号；忽略纯空白输入。
func SetVersion(v string) {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return
	}
	versionMu.Lock()
	buildVersion = trimmed
	versionMu.Unlock()
}

// Config 是 HBots 服务端装配层拥有的完整配置。
type Config struct {
	Workspace string       `koanf:"workspace"`
	Kernel    KernelConfig `koanf:"kernel"`
	Auth      AuthConfig   `koanf:"auth"`
	Secret    SecretConfig `koanf:"secret"`
	Ticket    TicketConfig `koanf:"ticket"`
	Notify    NotifyConfig `koanf:"notify"`
	Cron      CronConfig   `koanf:"cron"`
	HTTP      HTTPConfig   `koanf:"httpclient"`
	Server    ServerConfig `koanf:"server"`
	Hook      hook.Config  `koanf:"hook"`
}

// ServerConfig 保存服务端监听相关的配置分组。
type ServerConfig struct {
	HTTP ListenConfig `koanf:"http"`
}

// ListenConfig 描述服务端各 HTTP 监听端口与超时配置。
type ListenConfig struct {
	Addr              string        `koanf:"addr"`
	OpsAddr           string        `koanf:"ops_addr"`
	HookAddr          string        `koanf:"hook_addr"`
	PublicURL         string        `koanf:"public_url"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout"`
	ShutdownTimeout   time.Duration `koanf:"shutdown_timeout"`
}

// KernelConfig 配置 BotGate 内核数据库与流水线目录。
type KernelConfig struct {
	DBPath          string `koanf:"db_path"`
	WorkflowsDBPath string `koanf:"workflows_db_path"`
	PipelinesDir    string `koanf:"pipelines_dir"`
}

// AuthConfig 配置 auth 子系统数据库与签名密钥。
type AuthConfig struct {
	DBPath      string `koanf:"db_path"`
	SignKeyFile string `koanf:"sign_key_file"`
	SignKey     []byte `koanf:"-"`
}

// SecretConfig 配置 secret 子系统数据库、命名空间及主/私钥。
type SecretConfig struct {
	DBPath         string `koanf:"db_path"`
	Namespace      string `koanf:"namespace"`
	MasterKeyFile  string `koanf:"master_key_file"`
	PrivateKeyFile string `koanf:"private_key_file"`
	MasterKey      []byte `koanf:"-"`
	PrivateKey     []byte `koanf:"-"`
}

// TicketConfig 配置 ticket 子系统数据库路径。
type TicketConfig struct {
	DBPath string `koanf:"db_path"`
}

// NotifyConfig 配置 notify 子系统数据库路径与静态出站 Webhook。
type NotifyConfig struct {
	DBPath   string          `koanf:"db_path"`
	Webhooks []NotifyWebhook `koanf:"webhooks"`
}

// NotifyWebhook 描述静态配置的出站通知 Webhook。
type NotifyWebhook struct {
	URL     string            `koanf:"url"`
	Secret  string            `koanf:"secret"`
	Headers map[string]string `koanf:"headers"`
}

// CronConfig 配置 cron 子系统数据库路径、同步间隔与静态任务。
type CronConfig struct {
	DBPath       string        `koanf:"db_path"`
	SyncInterval time.Duration `koanf:"sync_interval"`
	Jobs         []CronJob     `koanf:"jobs"`
}

// CronJob 描述单个静态定时任务定义。
type CronJob struct {
	Name      string         `koanf:"name"`
	Schedule  string         `koanf:"schedule"`
	Interval  time.Duration  `koanf:"interval"`
	Immediate bool           `koanf:"immediate"`
	Payload   map[string]any `koanf:"payload"`
}

// HTTPConfig 配置 httpclient 子系统的超时、响应上限与可选自定义传输。
type HTTPConfig struct {
	Timeout          time.Duration     `koanf:"timeout"`
	MaxResponseBytes int64             `koanf:"max_response_bytes"`
	Transport        http.RoundTripper `koanf:"-"`
}

// DefaultConfig 返回默认服务端装配配置；在 [LoadFile] 或 [Config.Resolve] 前路径保持相对值。
func DefaultConfig() Config {
	return Config{
		Kernel: KernelConfig{DBPath: "./data/botgate.db", WorkflowsDBPath: "./data/workflows.db", PipelinesDir: "./pipelines"},
		Auth:   AuthConfig{DBPath: "./data/auth.db", SignKeyFile: "./keys/auth.sign"},
		Secret: SecretConfig{DBPath: "./data/secret.db", Namespace: "secret", MasterKeyFile: "./keys/secret.master", PrivateKeyFile: "./keys/secret.private"},
		Ticket: TicketConfig{DBPath: "./data/ticket.db"},
		Notify: NotifyConfig{DBPath: "./data/notify.db"},
		Cron:   CronConfig{DBPath: "./data/cron.db"},
		Hook:   hook.DefaultConfig(),
		Server: ServerConfig{HTTP: ListenConfig{Addr: ":8080", ReadHeaderTimeout: 10 * time.Second, ShutdownTimeout: 5 * time.Second}},
	}
}

// ResolveHome 返回服务端数据目录绝对路径；explicit 为空时默认 ~/.hbots/server。
func ResolveHome(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return filepath.Abs(path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Join(home, ".hbots", "server"))
}

// DefaultHome 返回默认服务端数据目录 ~/.hbots/server 的绝对路径。
func DefaultHome() (string, error) { return ResolveHome("") }

// ConfigPath 返回服务端配置文件路径；explicit 非空时优先使用 explicit，否则返回 home/config.yaml。
func ConfigPath(home, explicit string) string {
	if path := strings.TrimSpace(explicit); path != "" {
		return path
	}
	return filepath.Join(home, "config.yaml")
}

// LoadFile 读取指定配置文件（或目录下的 config.yaml），合并默认值、解析相对路径、注入密钥并执行校验。
func LoadFile(configPath string) (Config, error) {
	cfgPath, err := filepath.Abs(configPath)
	if err != nil {
		return Config{}, err
	}
	if info, statErr := os.Stat(cfgPath); statErr == nil && info.IsDir() {
		cfgPath = filepath.Join(cfgPath, "config.yaml")
	}
	cfg, err := Load(DefaultConfig(), WithFile(cfgPath), WithEnvPrefix(""))
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Resolve(filepath.Dir(cfgPath)); err != nil {
		return Config{}, err
	}
	return cfg, cfg.Validate()
}

// Resolve 以 base 为基准解析相对路径、补齐默认超时与命名空间，并在密钥字节为空时读取密钥文件。
func (c *Config) Resolve(base string) error {
	if c.Workspace = strings.TrimSpace(c.Workspace); c.Workspace == "" {
		c.Workspace = base
	} else if !filepath.IsAbs(c.Workspace) {
		c.Workspace = filepath.Join(base, c.Workspace)
	}
	root := c.Workspace
	c.Kernel.DBPath = absPath(root, c.Kernel.DBPath)
	c.Kernel.WorkflowsDBPath = absPath(root, c.Kernel.WorkflowsDBPath)
	c.Kernel.PipelinesDir = absPath(root, c.Kernel.PipelinesDir)
	c.Auth.DBPath = absPath(root, c.Auth.DBPath)
	c.Auth.SignKeyFile = absPath(root, c.Auth.SignKeyFile)
	c.Secret.DBPath = absPath(root, c.Secret.DBPath)
	c.Secret.MasterKeyFile = absPath(root, c.Secret.MasterKeyFile)
	c.Secret.PrivateKeyFile = absPath(root, c.Secret.PrivateKeyFile)
	c.Ticket.DBPath = absPath(root, c.Ticket.DBPath)
	c.Notify.DBPath = absPath(root, c.Notify.DBPath)
	c.Cron.DBPath = absPath(root, c.Cron.DBPath)
	c.Hook.DBPath = absPath(root, c.Hook.DBPath)
	if strings.TrimSpace(c.Hook.DBPath) == "" {
		c.Hook.DBPath = absPath(root, "./data/hook.db")
	}
	if strings.TrimSpace(c.Secret.Namespace) == "" {
		c.Secret.Namespace = "secret"
	}
	if strings.TrimSpace(c.Server.HTTP.Addr) == "" {
		c.Server.HTTP.Addr = ":8080"
	}
	c.Server.HTTP.OpsAddr = strings.TrimSpace(c.Server.HTTP.OpsAddr)
	c.Server.HTTP.HookAddr = strings.TrimSpace(c.Server.HTTP.HookAddr)
	c.Server.HTTP.PublicURL = strings.TrimSpace(c.Server.HTTP.PublicURL)
	if norm, err := normalizePublicURL(c.Server.HTTP.PublicURL); err == nil {
		c.Server.HTTP.PublicURL = norm
	}
	if c.Server.HTTP.ReadHeaderTimeout <= 0 {
		c.Server.HTTP.ReadHeaderTimeout = 10 * time.Second
	}
	if c.Server.HTTP.ShutdownTimeout <= 0 {
		c.Server.HTTP.ShutdownTimeout = 5 * time.Second
	}
	var err error
	if len(c.Auth.SignKey) == 0 {
		c.Auth.SignKey, err = readKey(c.Auth.SignKeyFile)
		if err != nil {
			return err
		}
	}
	if len(c.Secret.MasterKey) == 0 {
		c.Secret.MasterKey, err = readKey(c.Secret.MasterKeyFile)
		if err != nil {
			return err
		}
	}
	if len(c.Secret.PrivateKey) == 0 {
		c.Secret.PrivateKey, err = readKey(c.Secret.PrivateKeyFile)
		if err != nil {
			return err
		}
	}
	return nil
}

// Validate 校验必需路径、密钥长度、监听地址、public_url 以及 hook 配置合法性。
func (c Config) Validate() error {
	for _, path := range []string{c.Kernel.DBPath, c.Kernel.WorkflowsDBPath, c.Kernel.PipelinesDir, c.Auth.DBPath, c.Secret.DBPath, c.Ticket.DBPath, c.Notify.DBPath, c.Cron.DBPath} {
		if strings.TrimSpace(path) == "" {
			return fmt.Errorf("assembly paths are required")
		}
	}
	if len(c.Auth.SignKey) == 0 {
		return fmt.Errorf("auth sign_key is required")
	}
	if len(c.Secret.MasterKey) != 32 || len(c.Secret.PrivateKey) != 32 {
		return fmt.Errorf("secret master_key and private_key must be 32 bytes")
	}
	if strings.TrimSpace(c.Server.HTTP.Addr) == "" {
		return fmt.Errorf("server.http.addr is required")
	}
	if _, err := normalizePublicURL(c.Server.HTTP.PublicURL); err != nil {
		return err
	}
	if strings.TrimSpace(c.Server.HTTP.HookAddr) != "" && len(c.Hook.Endpoints) == 0 {
		return fmt.Errorf("server.http.hook_addr requires hook.endpoints")
	}
	return c.Hook.Validate()
}

// normalizePublicURL 校验并规范化 server.http.public_url，仅允许纯 scheme://host[:port]。
func normalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("server.http.public_url is invalid: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("server.http.public_url must use http or https scheme")
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("server.http.public_url must include a host")
	}
	if u.User != nil {
		return "", fmt.Errorf("server.http.public_url must not include userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("server.http.public_url must not include query parameters")
	}
	if u.Fragment != "" || u.RawFragment != "" || strings.Contains(raw, "#") {
		return "", fmt.Errorf("server.http.public_url must not include a fragment")
	}
	if (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return "", fmt.Errorf("server.http.public_url must not include a path")
	}
	return scheme + "://" + u.Host, nil
}

// absPath 将非空且非 :memory: 的相对路径基于 base 解析为绝对路径。
func absPath(base, p string) string {
	if p = strings.TrimSpace(p); p == "" || p == ":memory:" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// readKey 从磁盘读取非空密钥文件字节内容。
func readKey(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("key file is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("key file %q is empty", path)
	}
	return raw, nil
}
