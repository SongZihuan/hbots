package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/auth"
	authsvc "github.com/SongZihuan/hbots/auth/service"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/secret"
	secretsvc "github.com/SongZihuan/hbots/secret/service"
)

func loadAssembly(cmd *cobra.Command, configFile string) (app.Config, error) {
	cfgPath, err := resolveWorkspaceConfigPath(configFile)
	if err != nil {
		return app.Config{}, err
	}
	return app.Load(cfgPath)
}

func openAuth(cfg app.Config) (*authsvc.Service, error) {
	return auth.NewService(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey})
}

func openSecrets(cfg app.Config) (*secretsvc.Service, error) {
	return secret.NewService(secret.Config{DBPath: cfg.Secret.DBPath, MasterKey: cfg.Secret.MasterKey, PrivateKey: cfg.Secret.PrivateKey})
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
