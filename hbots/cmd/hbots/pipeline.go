package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/control"
)

func newPipelineCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "pipeline", Short: "列出或检查工作区流水线定义"}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")
	list := &cobra.Command{Use: "list", Short: "列出已加载的流水线名称、类型与路径", RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := control.LoadConfig(configFile)
		if err != nil {
			return err
		}
		items, err := app.ListPipelines(cfg.Kernel.PipelinesDir)
		if err != nil {
			return err
		}
		for _, item := range items {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "name=%s kind=%s path=%s\n", item.Name, item.Kind, item.Path)
		}
		return nil
	}}
	check := &cobra.Command{Use: "check", Short: "检查流水线语法与加载", RunE: func(cmd *cobra.Command, _ []string) error {
		cfgPath, err := control.ResolveConfigPath(configFile)
		if err != nil {
			return err
		}
		if err := app.Check(cfgPath); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "流水线检查通过。")
		return nil
	}}
	cmd.AddCommand(list, check)
	return cmd
}
