package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/repinit"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

func newServeCmd() *cobra.Command {
	configFile, precheck := "", false
	var setList []string
	cmd := &cobra.Command{Use: "serve", Short: "Start the BotGate gateway from config; stop on SIGINT/SIGTERM", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := resolveWorkspaceConfigPath(configFile)
		if err != nil {
			return err
		}
		cfg, err := workspace.LoadWorkspaceConfig(cfgPath, setList)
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
		return gateway.Serve(cmd.Context(), cfg)
	}}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file or workspace directory")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override config key=value (repeatable)")
	cmd.Flags().BoolVar(&precheck, "validate", false, "Run hbots validate before serving")
	return cmd
}

func newValidateCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "validate", Short: "Statically check config.yaml and *.star pipelines", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := resolveWorkspaceConfigPath(configFile)
		if err != nil {
			return err
		}
		if app.LooksLikeAssembly(cfgPath) {
			if err := app.Check(cfgPath); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "校验通过：配置、密钥、工作区与流水线均合法。")
			return nil
		}
		return printValidate(cmd, cfgPath)
	}}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file or workspace directory")
	return cmd
}

func printValidate(cmd *cobra.Command, path string) error {
	report, err := workspace.Check(path)
	if err != nil {
		return err
	}
	for _, issue := range report.Issues {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), issue.String())
	}
	if report.Failed() {
		return report.Error()
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "校验通过：配置与流水线均符合默认鉴权守卫规则。")
	return nil
}

func resolveWorkspaceConfigPath(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	for _, candidate := range []string{"config.yaml", filepath.Join(repinit.DefaultWorkspace, "config.yaml")} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到配置文件：请使用 -c 指定，或先运行 hbots init")
}
