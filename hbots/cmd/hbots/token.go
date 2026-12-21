package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/host"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	"github.com/SongZihuan/hbots/hbots/internal/repinit"
)

func newTokenCmd() *cobra.Command {
	var storePath, configFile string
	cmd := &cobra.Command{Use: "token", Short: "管理本地哈希身份 Token（明文只在签发时打印一次）"}
	cmd.PersistentFlags().StringVar(&storePath, "store", "", "auth 数据库文件、其所在目录，或 tokens.json")
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "工作区 config.yaml 或目录；未给 --store 时从中解析 auth db_path")
	open := func() (*authsvc.TokenStore, error) { return openManagedTokenStore(storePath, configFile) }
	var subject string
	var scopes []string
	issue := &cobra.Command{Use: "issue", Short: "签发随机 Token，明文只打印一次", RunE: func(cmd *cobra.Command, _ []string) error {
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
	list := &cobra.Command{Use: "list", Short: "列出 Token 元信息，不输出明文或哈希", RunE: func(cmd *cobra.Command, _ []string) error {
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
	cmd := &cobra.Command{Use: use, Short: verb + "指定 id 的 Token", RunE: func(cmd *cobra.Command, _ []string) error {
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

func openManagedTokenStore(storePath, configPath string) (*authsvc.TokenStore, error) {
	if storePath = strings.TrimSpace(storePath); storePath != "" {
		return authsvc.OpenTokenStore(tokenFileBesideAuthDB(storePath))
	}
	cfgPath, err := resolveWorkspaceConfig(configPath)
	if err != nil {
		return nil, err
	}
	return host.OpenTokenStore(cfgPath)
}

// tokenFileBesideAuthDB maps an auth database file, its directory, or tokens.json
// onto the hashed token file that sits beside auth.db.
func tokenFileBesideAuthDB(storePath string) string {
	storePath = filepath.Clean(storePath)
	if info, err := os.Stat(storePath); err == nil && info.IsDir() {
		return filepath.Join(storePath, "tokens.json")
	}
	if strings.EqualFold(filepath.Base(storePath), "tokens.json") {
		return storePath
	}
	return filepath.Join(filepath.Dir(storePath), "tokens.json")
}

func resolveWorkspaceConfig(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		return path, nil
	}
	for _, candidate := range []string{"config.yaml", filepath.Join(repinit.DefaultWorkspace, "config.yaml")} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到配置文件：请使用 --store 指定 auth 数据库，或使用 -c 指定，或先运行 hbots init / botgate init")
}
