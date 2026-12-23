package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/server/control"
)

func newUserCmd() *cobra.Command {
	var configFile string
	cmd := &cobra.Command{Use: "user", Short: "管理装配层用户、身份与 Token"}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "装配层 config.yaml 或工作区目录")
	withControl := func(fn func(*cobra.Command, *control.Service) error) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, _ []string) error {
			svc, err := control.Open(configFile)
			if err != nil {
				return err
			}
			return fn(cmd, svc)
		}
	}
	var name string
	var roles []string
	pair := &cobra.Command{Use: "pair-admin", Short: "配对首次 admin 并签发 Token", RunE: withControl(func(cmd *cobra.Command, svc *control.Service) error {
		res, err := svc.PairAdmin(name)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已配对 admin id=%s name=%s\n已签发 Token（仅显示一次，请立即保存）：\n  id=%s user_id=%s\n%s\n", res.User.ID, res.User.Name, res.Token.Info.ID, res.Token.Info.UserID, res.Token.Plain)
		return nil
	})}
	pair.Flags().StringVar(&name, "name", "admin", "首次 admin 名称")
	create := &cobra.Command{Use: "create", Short: "创建用户", RunE: withControl(func(cmd *cobra.Command, svc *control.Service) error {
		user, err := svc.CreateUser(name, roles)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "id=%s name=%s status=%s roles=%s\n", user.ID, user.Name, user.Status, strings.Join(user.Roles, ","))
		return nil
	})}
	create.Flags().StringVar(&name, "name", "", "用户名")
	create.Flags().StringSliceVar(&roles, "role", nil, "角色（可重复）")
	_ = create.MarkFlagRequired("name")
	_ = create.MarkFlagRequired("role")
	list := &cobra.Command{Use: "list", Short: "列出用户", RunE: withControl(func(cmd *cobra.Command, svc *control.Service) error {
		users, err := svc.ListUsers()
		if err != nil {
			return err
		}
		for _, user := range users {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "id=%s name=%s status=%s roles=%s\n", user.ID, user.Name, user.Status, strings.Join(user.Roles, ","))
		}
		return nil
	})}
	var userID, tokenID string
	issue := &cobra.Command{Use: "issue-token", Short: "为用户签发 Token，明文只打印一次", RunE: withControl(func(cmd *cobra.Command, svc *control.Service) error {
		issued, err := svc.IssueToken(userID)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已签发 Token（仅显示一次，请立即保存）：\n  id=%s user_id=%s\n%s\n", issued.Info.ID, issued.Info.UserID, issued.Plain)
		return nil
	})}
	issue.Flags().StringVar(&userID, "id", "", "用户 ID")
	_ = issue.MarkFlagRequired("id")
	revoke := &cobra.Command{Use: "revoke-token", Short: "吊销 Token", RunE: withControl(func(cmd *cobra.Command, svc *control.Service) error {
		if err := svc.RevokeToken(tokenID); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已吊销 Token %s。\n", tokenID)
		return nil
	})}
	revoke.Flags().StringVar(&tokenID, "id", "", "Token ID")
	_ = revoke.MarkFlagRequired("id")
	listTokens := &cobra.Command{Use: "list-tokens", Short: "列出 Token 元信息，不输出明文", RunE: withControl(func(cmd *cobra.Command, svc *control.Service) error {
		items, err := svc.ListTokens(userID)
		if err != nil {
			return err
		}
		for _, item := range items {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "id=%s user_id=%s created_at=%s revoked=%t\n", item.ID, item.UserID, item.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), item.Revoked)
		}
		return nil
	})}
	listTokens.Flags().StringVar(&userID, "id", "", "可选用户 ID")
	cmd.AddCommand(pair, create, list, issue, revoke, listTokens)
	return cmd
}
