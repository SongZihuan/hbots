// Package app is the sole HBots product assembly layer.
// Configuration files, defaults, relative paths, and key material are resolved
// here. botgate and the six subsystems receive only in-process values.
package app

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

// Config is the hbots-owned assembly configuration.
type Config struct {
	Workspace string        `koanf:"workspace"`
	Kernel    KernelConfig  `koanf:"kernel"`
	Auth      AuthConfig    `koanf:"auth"`
	Secret    SecretConfig  `koanf:"secret"`
	Ticket    TicketConfig  `koanf:"ticket"`
	Notify    NotifyConfig  `koanf:"notify"`
	Cron      CronConfig    `koanf:"cron"`
	HTTP      HTTPConfig    `koanf:"httpclient"`
	Server    ServerConfig  `koanf:"server"`
	Inbound   InboundConfig `koanf:"inbound"`
}

type ServerConfig struct {
	HTTP ListenConfig `koanf:"http"`
}

type ListenConfig struct {
	Addr              string        `koanf:"addr"`
	OpsAddr           string        `koanf:"ops_addr"`
	InboundAddr       string        `koanf:"inbound_addr"`
	PublicURL         string        `koanf:"public_url"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout"`
	ShutdownTimeout   time.Duration `koanf:"shutdown_timeout"`
}

type InboundConfig struct {
	DBPath       string            `koanf:"db_path"`
	MaxBodyBytes int64             `koanf:"max_body_bytes"`
	Endpoints    []InboundEndpoint `koanf:"endpoints"`
}

type InboundEndpoint struct {
	Name         string `koanf:"name"`
	SecretHeader string `koanf:"secret_header"`
	SecretName   string `koanf:"secret_name"`
	DedupPath    string `koanf:"dedup_path"`
	Pipeline     string `koanf:"pipeline"`
}

type KernelConfig struct {
	DBPath          string `koanf:"db_path"`
	WorkflowsDBPath string `koanf:"workflows_db_path"`
	PipelinesDir    string `koanf:"pipelines_dir"`
}

type AuthConfig struct {
	DBPath      string `koanf:"db_path"`
	SignKeyFile string `koanf:"sign_key_file"`
	SignKey     []byte `koanf:"-"`
}

type SecretConfig struct {
	DBPath         string `koanf:"db_path"`
	Namespace      string `koanf:"namespace"`
	MasterKeyFile  string `koanf:"master_key_file"`
	PrivateKeyFile string `koanf:"private_key_file"`
	MasterKey      []byte `koanf:"-"`
	PrivateKey     []byte `koanf:"-"`
}

type TicketConfig struct {
	DBPath string `koanf:"db_path"`
}

type NotifyConfig struct {
	DBPath   string          `koanf:"db_path"`
	Webhooks []NotifyWebhook `koanf:"webhooks"`
}

type NotifyWebhook struct {
	URL     string            `koanf:"url"`
	Secret  string            `koanf:"secret"`
	Headers map[string]string `koanf:"headers"`
}

type CronConfig struct {
	DBPath       string        `koanf:"db_path"`
	SyncInterval time.Duration `koanf:"sync_interval"`
	Jobs         []CronJob     `koanf:"jobs"`
}

type CronJob struct {
	Name      string         `koanf:"name"`
	Schedule  string         `koanf:"schedule"`
	Interval  time.Duration  `koanf:"interval"`
	Immediate bool           `koanf:"immediate"`
	Payload   map[string]any `koanf:"payload"`
}

type HTTPConfig struct {
	Timeout          time.Duration     `koanf:"timeout"`
	MaxResponseBytes int64             `koanf:"max_response_bytes"`
	Transport        http.RoundTripper `koanf:"-"`
}

// DefaultConfig returns assembly defaults. Paths stay relative until Load or New resolves them.
func DefaultConfig() Config {
	return Config{
		Kernel:  KernelConfig{DBPath: "./data/botgate.db", WorkflowsDBPath: "./data/workflows.db", PipelinesDir: "./pipelines"},
		Auth:    AuthConfig{DBPath: "./data/auth.db", SignKeyFile: "./keys/auth.sign"},
		Secret:  SecretConfig{DBPath: "./data/secret.db", Namespace: "secret", MasterKeyFile: "./keys/secret.master", PrivateKeyFile: "./keys/secret.private"},
		Ticket:  TicketConfig{DBPath: "./data/ticket.db"},
		Notify:  NotifyConfig{DBPath: "./data/notify.db"},
		Cron:    CronConfig{DBPath: "./data/cron.db"},
		Inbound: InboundConfig{DBPath: "./data/inbound.db", MaxBodyBytes: 1 << 20},
		Server:  ServerConfig{HTTP: ListenConfig{Addr: ":8080", ReadHeaderTimeout: 10 * time.Second, ShutdownTimeout: 5 * time.Second}},
	}
}

// Load reads a config file, merges defaults, resolves relative paths, and injects key bytes.
func Load(configPath string) (Config, error) {
	cfgPath, err := filepath.Abs(configPath)
	if err != nil {
		return Config{}, err
	}
	if info, statErr := os.Stat(cfgPath); statErr == nil && info.IsDir() {
		cfgPath = filepath.Join(cfgPath, "config.yaml")
	}
	cfg, err := config.Load(DefaultConfig(), config.WithFile(cfgPath), config.WithEnvPrefix(""))
	if err != nil {
		return Config{}, err
	}
	if err := cfg.resolve(filepath.Dir(cfgPath)); err != nil {
		return Config{}, err
	}
	return cfg, cfg.Validate()
}

func (c *Config) resolve(base string) error {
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
	c.Inbound.DBPath = absPath(root, c.Inbound.DBPath)
	if strings.TrimSpace(c.Inbound.DBPath) == "" {
		c.Inbound.DBPath = absPath(root, "./data/inbound.db")
	}
	if c.Inbound.MaxBodyBytes <= 0 {
		c.Inbound.MaxBodyBytes = 1 << 20
	}
	if strings.TrimSpace(c.Secret.Namespace) == "" {
		c.Secret.Namespace = "secret"
	}
	if strings.TrimSpace(c.Server.HTTP.Addr) == "" {
		c.Server.HTTP.Addr = ":8080"
	}
	c.Server.HTTP.OpsAddr = strings.TrimSpace(c.Server.HTTP.OpsAddr)
	c.Server.HTTP.InboundAddr = strings.TrimSpace(c.Server.HTTP.InboundAddr)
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
	if strings.TrimSpace(c.Server.HTTP.InboundAddr) != "" && len(c.Inbound.Endpoints) == 0 {
		return fmt.Errorf("server.http.inbound_addr requires inbound.endpoints")
	}
	seen := map[string]struct{}{}
	for _, ep := range c.Inbound.Endpoints {
		name := strings.TrimSpace(ep.Name)
		if name == "" || strings.TrimSpace(ep.SecretHeader) == "" || strings.TrimSpace(ep.SecretName) == "" || strings.TrimSpace(ep.DedupPath) == "" || strings.TrimSpace(ep.Pipeline) == "" {
			return fmt.Errorf("inbound endpoint requires name, secret_header, secret_name, dedup_path, and pipeline")
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("duplicate inbound endpoint %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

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

func absPath(base, p string) string {
	if p = strings.TrimSpace(p); p == "" || p == ":memory:" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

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
