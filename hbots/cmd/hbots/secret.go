package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/control"
)

func newSecretCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "secret", Short: "管理装配层密钥（不输出明文）"}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")
	var name, valueFile string
	set := &cobra.Command{Use: "set", Short: "写入或更新密钥，值来自 stdin 或 --value-file", RunE: func(cmd *cobra.Command, _ []string) error {
		svc, err := control.Open(configFile)
		if err != nil {
			return err
		}
		value, err := readSecretValue(cmd, valueFile)
		if err != nil {
			return err
		}
		if err := svc.SetSecret(name, value); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已写入密钥 %s\n", name)
		return nil
	}}
	set.Flags().StringVar(&name, "name", "", "密钥名")
	set.Flags().StringVar(&valueFile, "value-file", "", "从文件读取密钥值")
	_ = set.MarkFlagRequired("name")
	list := &cobra.Command{Use: "list", Short: "列出密钥名", RunE: func(cmd *cobra.Command, _ []string) error {
		svc, err := control.Open(configFile)
		if err != nil {
			return err
		}
		names, err := svc.ListSecrets()
		if err != nil {
			return err
		}
		for _, item := range names {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), item)
		}
		return nil
	}}
	del := &cobra.Command{Use: "delete", Short: "删除密钥", RunE: func(cmd *cobra.Command, _ []string) error {
		svc, err := control.Open(configFile)
		if err != nil {
			return err
		}
		if err := svc.DeleteSecret(name); err != nil {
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

func readSecretValue(cmd *cobra.Command, valueFile string) (string, error) {
	var raw []byte
	var err error
	switch {
	case strings.TrimSpace(valueFile) != "":
		raw, err = os.ReadFile(valueFile)
	default:
		raw, err = io.ReadAll(cmd.InOrStdin())
	}
	if err != nil {
		return "", fmt.Errorf("读取密钥失败")
	}
	value := strings.TrimRight(string(raw), "\r\n")
	if value == "" {
		return "", fmt.Errorf("密钥值不能为空：请通过 stdin 或 --value-file 提供")
	}
	return value, nil
}
