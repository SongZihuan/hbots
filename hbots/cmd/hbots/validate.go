package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/control"
)

func newValidateCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "validate", Short: "Statically check config.yaml and *.star pipelines", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := control.ResolveConfigPath(configFile)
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
