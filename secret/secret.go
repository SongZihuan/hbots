package secret

import (
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/secret/internal/plugin"
	"github.com/SongZihuan/hbots/secret/internal/service"
)

// Service 表示加密密钥库服务。
type Service = service.Service

// Resolver 按键名解析已存储的密钥明文。
type Resolver = service.Resolver

// Config 配置加密密钥库服务。
type Config = service.Config

// NewService 打开加密密钥库服务。
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// Seal 使用 X25519 + HKDF-SHA256 + AES-256-GCM 针对服务端公钥加密明文。
func Seal(serverPubKey []byte, plaintext string) ([]byte, error) {
	return service.Seal(serverPubKey, plaintext)
}

// NewPlugin 通过 plugin.Provider 接口将 svc 适配为 [contract.Plugin]。
func NewPlugin(svc *Service, namespace string) contract.Plugin {
	if svc == nil {
		return plugin.New(nil, namespace)
	}
	return plugin.New(svc.Resolver(), namespace)
}
