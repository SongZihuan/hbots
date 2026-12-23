package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

const defaultWorkspace = "./.botgate"

func newValidateCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "validate", Short: "Statically check config.yaml and *.star pipelines", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := resolveWorkspaceConfigPath(configFile)
		if err != nil {
			return err
		}
		if err := app.Check(cfgPath); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "校验通过：配置、密钥、工作区与流水线均合法。")
		return nil
	}}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file or workspace directory")
	return cmd
}

func resolveWorkspaceConfigPath(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	for _, candidate := range []string{"config.yaml", filepath.Join(defaultWorkspace, "config.yaml")} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到配置文件：请使用 -c 指定，或创建 config.yaml")
}
