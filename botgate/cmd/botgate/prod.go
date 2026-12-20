package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
	"github.com/SongZihuan/hbots/botgate/internal/validate"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

const defaultWorkspace = "./.botgate"

//go:embed workspace
var workspaceFS embed.FS

var pluginDefaultDB = map[string]string{"auth": "./data/auth.db", "kv": "./data/kv.db", "channel": "./data/inbox.db", "work": "./data/works.db", "cron": "./data/cron.db", "notify": "./data/notify.db", "githubflow": "./data/githubflow.db"}

func newInitCmd() *cobra.Command {
	var dir string
	cmd := &cobra.Command{Use: "init", Short: "Initialize a production workspace skeleton", RunE: func(cmd *cobra.Command, _ []string) error { return runInit(cmd, dir) }}
	cmd.Flags().StringVar(&dir, "dir", defaultWorkspace, "Production workspace directory")
	return cmd
}

func runInit(cmd *cobra.Command, dir string) error {
	if dir = filepath.Clean(strings.TrimSpace(dir)); dir == "" || dir == "." {
		dir = defaultWorkspace
	}
	for _, sub := range []string{"data", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return err
		}
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		raw, err := workspaceFS.ReadFile("workspace/config.yaml")
		if err != nil {
			return err
		}
		if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
			return err
		}
	}
	if err := copyWorkspacePipelines(filepath.Join(dir, "pipelines")); err != nil {
		return err
	}
	cfg, err := loadWorkspaceConfig(cfgPath, nil)
	if err != nil {
		return err
	}
	if _, err := app.Init(cmd.Context(), cfg); err != nil {
		return err
	}
	store, err := openTokenStore(cfgPath)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "已初始化 BotGate 生产工作区：%s\n  配置: %s\n", dir, cfgPath)
	existing, err := store.List(cmd.Context())
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		_, _ = fmt.Fprintln(out, "工作区已有 Token，未重新签发。请使用 botgate token issue。")
		return nil
	}
	plain, info, err := store.Issue(cmd.Context(), "admin", []string{"admin"})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "初始凭证（仅显示一次，请立即保存）：\n  id=%s subject=%s\n%s\n", info.ID, info.Subject, plain)
	return nil
}

func copyWorkspacePipelines(dst string) error {
	return fs.WalkDir(workspaceFS, "workspace/pipelines", func(path string, d fs.DirEntry, err error) error {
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

func newServeCmd() *cobra.Command {
	configFile, precheck := "", false
	var setList []string
	cmd := &cobra.Command{Use: "serve", Short: "Start BotGate from config; stop on SIGINT/SIGTERM", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := resolveConfigPath(configFile)
		if err != nil {
			return err
		}
		cfg, err := loadWorkspaceConfig(cfgPath, setList)
		if err != nil {
			return err
		}
		if precheck {
			if len(setList) > 0 {
				return fmt.Errorf("serve --validate 只校验配置文件，不能与 --set 同时使用")
			}
			for _, env := range os.Environ() {
				name, _, _ := strings.Cut(env, "=")
				key := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(name, "BOTGATE_")), "__", ".")
				if strings.HasPrefix(name, "BOTGATE_") && (strings.HasPrefix(key, "engine.") || strings.HasPrefix(key, "server.") || strings.HasPrefix(key, "plugins.") || key == "engine" || key == "server" || key == "plugins") {
					return fmt.Errorf("serve --validate 只校验配置文件，请先取消 BOTGATE_* 覆盖或把生效值写回 config.yaml")
				}
			}
			if err := printValidate(cmd, cfgPath); err != nil {
				return err
			}
		}
		return app.Serve(cmd.Context(), cfg)
	}}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file or workspace directory")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override config key=value (repeatable)")
	cmd.Flags().BoolVar(&precheck, "validate", false, "Run botgate validate before serving")
	return cmd
}

func newValidateCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "validate", Short: "Statically check config.yaml and *.star pipelines", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := resolveConfigPath(configFile)
		if err != nil {
			return err
		}
		return printValidate(cmd, cfgPath)
	}}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file or workspace directory")
	return cmd
}

func printValidate(cmd *cobra.Command, path string) error {
	report := validate.Check(validate.Options{Path: path})
	for _, issue := range report.Issues {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), issue.String())
	}
	if report.Failed() {
		return report.Error()
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "校验通过：配置与流水线均符合默认鉴权守卫规则。")
	return nil
}

func newTokenCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "token", Short: "Manage local hashed identity tokens"}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "Config file or workspace directory")
	open := func() (*authsvc.TokenStore, error) {
		cfgPath, err := resolveConfigPath(configFile)
		if err != nil {
			return nil, err
		}
		return openTokenStore(cfgPath)
	}
	var subject string
	var scopes []string
	issue := &cobra.Command{Use: "issue", Short: "Issue a random token and print it once", RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := open()
		if err != nil {
			return err
		}
		plain, info, err := store.Issue(cmd.Context(), subject, scopes)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已签发 Token（仅显示一次，请立即保存）：\n  id=%s subject=%s\n%s\n", info.ID, info.Subject, plain)
		return nil
	}}
	issue.Flags().StringVar(&subject, "subject", "", "Token subject")
	issue.Flags().StringSliceVar(&scopes, "scope", nil, "Scope (repeatable)")
	_ = issue.MarkFlagRequired("subject")
	list := &cobra.Command{Use: "list", Short: "List token metadata without plaintext or hashes", RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := open()
		if err != nil {
			return err
		}
		items, err := store.List(cmd.Context())
		if err != nil {
			return err
		}
		for _, item := range items {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "id=%s subject=%s scopes=%s created_at=%s revoked=%t\n", item.ID, item.Subject, strings.Join(item.Scopes, ","), item.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), item.Revoked)
		}
		return nil
	}}
	cmd.AddCommand(issue, list, tokenMutateCmd("revoke", "吊销", open, (*authsvc.TokenStore).Revoke), tokenMutateCmd("delete", "删除", open, (*authsvc.TokenStore).Delete))
	return cmd
}

func tokenMutateCmd(use, verb string, open func() (*authsvc.TokenStore, error), fn func(*authsvc.TokenStore, context.Context, string) error) *cobra.Command {
	var id string
	cmd := &cobra.Command{Use: use, Short: verb + " a token by id", RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := open()
		if err != nil {
			return err
		}
		if err := fn(store, cmd.Context(), id); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已%s Token %s。\n", verb, id)
		return nil
	}}
	cmd.Flags().StringVar(&id, "id", "", "Token ID")
	_ = cmd.MarkFlagRequired("id")
	return cmd
}

func resolveConfigPath(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	for _, candidate := range []string{"config.yaml", filepath.Join(defaultWorkspace, "config.yaml")} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到配置文件：请使用 -c 指定，或先运行 botgate init")
}

func openTokenStore(configPath string) (*authsvc.TokenStore, error) {
	cfg, err := loadWorkspaceConfig(configPath, nil)
	if err != nil {
		return nil, err
	}
	authDB, _ := cfg.PluginSpecOf("auth").Config["db_path"].(string)
	if authDB == "" || authDB == ":memory:" {
		return nil, fmt.Errorf("token 命令需要文件型 plugins.auth.config.db_path")
	}
	return authsvc.OpenTokenStore(filepath.Join(filepath.Dir(authDB), "tokens.json"))
}

func loadWorkspaceConfig(configPath string, setList []string) (app.Config, error) {
	cfgPath, err := configFilePath(configPath)
	if err != nil {
		return app.Config{}, err
	}
	cfg, err := app.LoadConfig(cfgPath, setList)
	if err != nil {
		return app.Config{}, err
	}
	cfg.Engine.DBPath = absFromConfig(cfgPath, cfg.Engine.DBPath)
	cfg.Engine.WorkflowsDBPath = absFromConfig(cfgPath, cfg.Engine.WorkflowsDBPath)
	cfg.Engine.PipelinesDir = absFromConfig(cfgPath, cfg.Engine.PipelinesDir)
	if cfg.Plugins == nil {
		cfg.Plugins = map[string]pluginhost.Spec{}
	}
	for name, def := range pluginDefaultDB {
		spec := cfg.Plugins[name]
		if spec.Config == nil {
			spec.Config = map[string]any{}
		}
		raw, _ := spec.Config["db_path"].(string)
		if strings.TrimSpace(raw) == "" {
			raw = def
		}
		spec.Config["db_path"] = absFromConfig(cfgPath, raw)
		cfg.Plugins[name] = spec
	}
	return cfg, nil
}

func configFilePath(path string) (string, error) {
	if info, err := os.Stat(path); err != nil {
		return "", err
	} else if info.IsDir() {
		path = filepath.Join(path, "config.yaml")
	}
	return filepath.Abs(path)
}

func absFromConfig(configPath, p string) string {
	if p = strings.TrimSpace(p); p == "" || p == ":memory:" || filepath.IsAbs(p) {
		return p
	}
	if cfgPath, err := configFilePath(configPath); err == nil {
		configPath = cfgPath
	}
	return filepath.Join(filepath.Dir(configPath), p)
}
