package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	"github.com/SongZihuan/hbots/hbots/internal/repinit"
	"github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

func newTokenCmd() *cobra.Command {
	var storePath, configFile string
	cmd := &cobra.Command{Use: "token", Short: "管理本地哈希身份 Token（明文只在签发时打印一次）"}
	cmd.PersistentFlags().StringVar(&storePath, "store", "", "auth 数据库文件（.db/.sqlite/.sqlite3）、其所在目录，或 tokens.json")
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
	if strings.TrimSpace(storePath) != "" {
		tokenFile, err := tokenFileBesideAuthDB(storePath)
		if err != nil {
			return nil, err
		}
		return authsvc.OpenTokenStore(tokenFile)
	}
	cfgPath, err := resolveWorkspaceConfig(configPath)
	if err != nil {
		return nil, err
	}
	return workspace.OpenTokenStore(cfgPath)
}

// tokenFileBesideAuthDB maps an auth database file, its directory, or tokens.json
// onto the hashed token file that sits beside auth.db.
// A path is a database file only when it already exists as a regular file, or when
// it does not exist and ends in .db, .sqlite, or .sqlite3. Anything else, including
// a missing directory and a path with a trailing separator, is a directory: tokens.json
// is created inside it. filepath.Clean drops the trailing separator, so that mark is
// read from the original path.
func tokenFileBesideAuthDB(storePath string) (string, error) {
	raw := strings.TrimSpace(storePath)
	if raw == "" {
		return "", fmt.Errorf("--store 不能为空")
	}
	asDir := hasTrailingPathSep(raw)
	cleaned := filepath.Clean(raw)
	info, err := os.Stat(cleaned)
	switch {
	case err == nil && info.IsDir():
		return filepath.Join(cleaned, "tokens.json"), nil
	case err == nil && asDir:
		return "", fmt.Errorf("--store %q 以路径分隔符结尾，但指向的不是目录", raw)
	case err == nil && strings.EqualFold(filepath.Base(cleaned), "tokens.json"):
		return cleaned, nil
	case err == nil:
		return filepath.Join(filepath.Dir(cleaned), "tokens.json"), nil
	case !os.IsNotExist(err):
		return "", err
	case strings.EqualFold(filepath.Base(cleaned), "tokens.json") && !asDir:
		return cleaned, nil
	case asDir || !isAuthDBPath(cleaned):
		return filepath.Join(cleaned, "tokens.json"), nil
	default:
		return filepath.Join(filepath.Dir(cleaned), "tokens.json"), nil
	}
}

func hasTrailingPathSep(path string) bool {
	return strings.HasSuffix(path, "/") || strings.HasSuffix(path, `\`) || strings.HasSuffix(path, string(os.PathSeparator))
}

func isAuthDBPath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".db", ".sqlite", ".sqlite3":
		return true
	default:
		return false
	}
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
	return "", fmt.Errorf("未找到配置文件：请使用 --store 指定 auth 数据库，或使用 -c 指定，或先运行 hbots init")
}
