package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/host"
	"github.com/SongZihuan/hbots/botgate/internal/app"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

const defaultWorkspace = "./.botgate"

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
	cfgPath, err := host.InitWorkspace(cmd.Context(), dir)
	if err != nil {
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
		_, _ = fmt.Fprintln(out, "工作区已有 Token，未重新签发。请使用 hbots token issue。")
		return nil
	}
	plain, info, err := store.Issue(cmd.Context(), "admin", []string{"admin"})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "初始凭证（仅显示一次，请立即保存）：\n  id=%s subject=%s\n%s\n", info.ID, info.Subject, plain)
	return nil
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
	report := host.Check(path)
	for _, issue := range report.Issues {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), issue.String())
	}
	if report.Failed() {
		return report.Error()
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "校验通过：配置与流水线均符合默认鉴权守卫规则。")
	return nil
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
	return host.OpenTokenStore(configPath)
}

func loadWorkspaceConfig(configPath string, setList []string) (app.Config, error) {
	return host.LoadWorkspaceConfig(configPath, setList)
}

func absFromConfig(configPath, p string) string {
	return host.AbsFromConfig(configPath, p)
}
