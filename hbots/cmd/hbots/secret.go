package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newSecretCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "secret", Short: "管理装配层密钥（不输出明文）"}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")
	var name, valueFile string
	set := &cobra.Command{Use: "set", Short: "写入或更新密钥，值来自 stdin 或 --value-file", RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := loadAssembly(cmd, configFile)
		if err != nil {
			return err
		}
		value, err := readSecretValue(cmd, valueFile)
		if err != nil {
			return err
		}
		svc, err := openSecrets(cfg)
		if err != nil {
			return err
		}
		defer func() { _ = svc.Close() }()
		if err := svc.Set(name, value); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已写入密钥 %s\n", name)
		return nil
	}}
	set.Flags().StringVar(&name, "name", "", "密钥名")
	set.Flags().StringVar(&valueFile, "value-file", "", "从文件读取密钥值")
	_ = set.MarkFlagRequired("name")
	list := &cobra.Command{Use: "list", Short: "列出密钥名", RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := loadAssembly(cmd, configFile)
		if err != nil {
			return err
		}
		svc, err := openSecrets(cfg)
		if err != nil {
			return err
		}
		defer func() { _ = svc.Close() }()
		for _, item := range svc.ListNames() {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), item)
		}
		return nil
	}}
	del := &cobra.Command{Use: "delete", Short: "删除密钥", RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := loadAssembly(cmd, configFile)
		if err != nil {
			return err
		}
		svc, err := openSecrets(cfg)
		if err != nil {
			return err
		}
		defer func() { _ = svc.Close() }()
		if err := svc.Delete(name); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已删除密钥 %s\n", name)
		return nil
	}}
	del.Flags().StringVar(&name, "name", "", "密钥名")
	_ = del.MarkFlagRequired("name")
	cmd.AddCommand(set, list, del)
	return cmd
}
