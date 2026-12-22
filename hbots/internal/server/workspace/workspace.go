// Package workspace loads BotGate server configuration and materializes the
// production workspace template. File, environment, and CLI override handling
// live here so the botgate kernel stays a pure Go library.
package workspace

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/SongZihuan/hbots/botgate"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

const defaultWorkspace = "./.botgate"

//go:embed templates
var workspaceFS embed.FS

var pluginDefaultDB = map[string]string{"auth": "./data/auth.db", "kv": "./data/kv.db", "channel": "./data/inbox.db", "work": "./data/works.db", "cron": "./data/cron.db", "notify": "./data/notify.db", "githubflow": "./data/githubflow.db"}

// ResolveWorkspace returns the directory Init will actually use.
func ResolveWorkspace(dir string) string {
	if dir = filepath.Clean(strings.TrimSpace(dir)); dir == "" || dir == "." {
		return defaultWorkspace
	}
	return dir
}

// LoadConfig loads and validates the four-layer server Config.
func LoadConfig(configFile string, setOverrides []string) (botgate.ServerConfig, error) {
	return loadConfig(configFile, setOverrides, true)
}

func loadConfig(configFile string, setOverrides []string, useEnv bool) (botgate.ServerConfig, error) {
	opts := []config.Option{
		config.WithFile(configFile),
		config.WithSetOverrides(setOverrides),
	}
	if !useEnv {
		opts = append(opts, config.WithEnvPrefix(""))
	}
	cfg, err := config.Load(botgate.DefaultServerConfig(), opts...)
	if err != nil {
		return botgate.ServerConfig{}, err
	}
	if err := cfg.Validate(); err != nil {
		return botgate.ServerConfig{}, err
	}
	return cfg, nil
}

// Init writes the production workspace skeleton and initializes the Core database.
// Existing config.yaml and pipeline files are left unchanged.
func Init(ctx context.Context, dir string) (string, error) {
	dir = ResolveWorkspace(dir)
	for _, sub := range []string{"data", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return "", err
		}
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		raw, err := workspaceFS.ReadFile("templates/config.yaml")
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
			return "", err
		}
	}
	if err := copyWorkspacePipelines(filepath.Join(dir, "pipelines")); err != nil {
		return "", err
	}
	cfg, err := LoadWorkspaceConfig(cfgPath, nil)
	if err != nil {
		return "", err
	}
	if _, err := botgate.Init(ctx, cfg); err != nil {
		return "", err
	}
	return cfgPath, nil
}

func copyWorkspacePipelines(dst string) error {
	return fs.WalkDir(workspaceFS, "templates/pipelines", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		target := filepath.Join(dst, filepath.Base(path))
		if _, statErr := os.Stat(target); statErr == nil {
			return nil
		}
		raw, err := workspaceFS.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o644)
	})
}

// LoadWorkspaceConfig loads config.yaml (or a workspace directory) and resolves relative paths.
func LoadWorkspaceConfig(configPath string, setList []string) (botgate.ServerConfig, error) {
	return loadWorkspaceConfig(configPath, setList, true)
}

func loadWorkspaceConfig(configPath string, setList []string, useEnv bool) (botgate.ServerConfig, error) {
	cfgPath, err := ConfigFilePath(configPath)
	if err != nil {
		return botgate.ServerConfig{}, err
	}
	cfg, err := loadConfig(cfgPath, setList, useEnv)
	if err != nil {
		return botgate.ServerConfig{}, err
	}
	cfg.Engine.DBPath = AbsFromConfig(cfgPath, cfg.Engine.DBPath)
	cfg.Engine.WorkflowsDBPath = AbsFromConfig(cfgPath, cfg.Engine.WorkflowsDBPath)
	cfg.Engine.PipelinesDir = AbsFromConfig(cfgPath, cfg.Engine.PipelinesDir)
	botgate.EnsurePluginMap(&cfg)
	for name, def := range pluginDefaultDB {
		spec := cfg.PluginSpecOf(name)
		if spec.Config == nil {
			spec.Config = map[string]any{}
		}
		raw, _ := spec.Config["db_path"].(string)
		if strings.TrimSpace(raw) == "" {
			raw = def
		}
		spec.Config["db_path"] = AbsFromConfig(cfgPath, raw)
		cfg.Plugins[name] = spec
	}
	return cfg, nil
}

// ConfigFilePath resolves a config file or a workspace directory to an absolute config.yaml path.
func ConfigFilePath(path string) (string, error) {
	if info, err := os.Stat(path); err != nil {
		return "", err
	} else if info.IsDir() {
		path = filepath.Join(path, "config.yaml")
	}
	return filepath.Abs(path)
}

// AbsFromConfig resolves p relative to the directory containing configPath.
func AbsFromConfig(configPath, p string) string {
	if p = strings.TrimSpace(p); p == "" || p == ":memory:" || filepath.IsAbs(p) {
		return p
	}
	if cfgPath, err := ConfigFilePath(configPath); err == nil {
		configPath = cfgPath
	}
	return filepath.Join(filepath.Dir(configPath), p)
}

// OpenTokenStore opens the hashed identity token store that sits beside auth.db.
func OpenTokenStore(configPath string) (*authsvc.TokenStore, error) {
	cfg, err := LoadWorkspaceConfig(configPath, nil)
	if err != nil {
		return nil, err
	}
	authDB, _ := cfg.PluginSpecOf("auth").Config["db_path"].(string)
	if authDB == "" || authDB == ":memory:" {
		return nil, fmt.Errorf("token 命令需要文件型 plugins.auth.config.db_path")
	}
	return authsvc.OpenTokenStore(filepath.Join(filepath.Dir(authDB), "tokens.json"))
}

// Check loads workspace configuration from the config file only and statically
// validates its pipelines. Environment overrides are ignored so validate inspects
// the workspace declaration rather than the process environment.
func Check(path string) (botgate.Report, error) {
	cfg, err := loadWorkspaceConfig(path, nil, false)
	if err != nil {
		return botgate.Report{}, err
	}
	return botgate.Check(cfg), nil
}

// Validate returns an error when Check finds any failing issue.
func Validate(path string) error {
	report, err := Check(path)
	if err != nil {
		return err
	}
	if report.Failed() {
		return report.Error()
	}
	return nil
}
