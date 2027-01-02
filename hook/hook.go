package hook

import (
	"net/http"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/hook/internal/plugin"
	"github.com/SongZihuan/hbots/hook/internal/service"
)

// Service 表示入站 Webhook 回调服务。
type Service = service.Service

// Config 配置入站 Webhook 回调端点与持久化存储。
type Config = service.Config

// Endpoint 将单个回调名称绑定到验证密钥、去重字段路径与目标流水线。
type Endpoint = service.Endpoint

// Runner 在不附加用户身份的前提下执行配置的流水线。
type Runner = service.Runner

// SecretLookup 按名称读取已存储的回调校验密钥。
type SecretLookup = service.SecretLookup

// DefaultConfig 返回回调存储默认配置；路径在调用方解析前保持相对形式。
func DefaultConfig() Config { return service.DefaultConfig() }

// NewService 打开入站 Webhook 回调服务。
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin 通过 plugin.Provider 接口将 svc 适配为 [contract.Plugin]。
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

// providerAdapter 将 *service.Service 适配为 plugin.Provider。
type providerAdapter struct{ svc *service.Service }

// Status 返回已配置的回调端点名称列表。
func (a providerAdapter) Status() any { return a.svc.Status() }

// Handler 返回处理 POST /v1/hooks/{name} 的 HTTP 处理器。
func Handler(svc *Service) http.Handler {
	if svc == nil {
		return nil
	}
	return svc.Handler()
}
