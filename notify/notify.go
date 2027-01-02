package notify

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/notify/internal/plugin"
	"github.com/SongZihuan/hbots/notify/internal/service"
)

// Service 表示通知与收件箱服务。
type Service = service.Service

// ListQuery 过滤收件箱列表查询条件。
type ListQuery = service.ListQuery

// Action 表示随通知消息存储的通用可执行按钮。
type Action = service.Action

// Config 配置通知与收件箱服务。
type Config = service.Config

// WebhookConfig 配置单个静态出站 Webhook 目标。
type WebhookConfig = service.WebhookConfig

// WebhookInput 用于创建或更新持久化 Webhook。
type WebhookInput = service.WebhookInput

// WebhookInfo 表示持久化 Webhook 的脱敏视图。
type WebhookInfo = service.WebhookInfo

// ErrWebhookNotFound 在指定 Webhook ID 不存在时返回。
var ErrWebhookNotFound = service.ErrWebhookNotFound

// ErrWebhookKeyRequired 在未配置加密密钥却尝试保存签名密钥或自定义请求头时返回。
var ErrWebhookKeyRequired = service.ErrWebhookKeyRequired

// ValidateWebhookTarget 校验并规范化 Webhook 目标字符串。
func ValidateWebhookTarget(target string) (string, error) { return service.ValidateTarget(target) }

// NewService 打开通知与收件箱服务。
func NewService(cfg Config) (*Service, error) {
	return service.Open(cfg)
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

// Notify 向目标发送不带按钮的通知消息。
func (a providerAdapter) Notify(ctx context.Context, to, kind string, payload map[string]any) error {
	return a.svc.Notify(ctx, to, kind, payload)
}

// Send 向目标发送可携带动作按钮的通知消息。
func (a providerAdapter) Send(ctx context.Context, to, kind string, payload map[string]any, actions any) error {
	return a.svc.Send(ctx, service.Message{To: to, Kind: kind, Payload: payload, Actions: actions})
}

// Run 启动后台出站 Webhook 投递循环。
func (a providerAdapter) Run(ctx context.Context) error {
	return a.svc.Run(ctx)
}

// List 查询指定用户与可选角色的收件箱消息。
func (a providerAdapter) List(ctx context.Context, userID, role string) (any, error) {
	q := service.ListQuery{UserID: userID, Role: role}
	if role != "" {
		q.Roles = []string{role}
	}
	return a.svc.List(ctx, q)
}

// ListInboxes 聚合查询指定用户及其全部角色的收件箱消息。
func (a providerAdapter) ListInboxes(ctx context.Context, userID string, roles []string) (any, error) {
	return a.svc.List(ctx, service.ListQuery{UserID: userID, Roles: roles})
}
