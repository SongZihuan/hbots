package opsapi

import (
	"encoding/json"
	"time"
)

// Webhook 描述脱敏后的出站通知 Webhook 配置。
type Webhook struct {
	// ID 是 Webhook 唯一标识。
	ID string `json:"id"`
	// Target 是匹配的通知目标（user:<id>、role:<role> 或 *）。
	Target string `json:"target"`
	// URL 是出站接收地址。
	URL string `json:"url"`
	// HasSecret 指示是否已配置签名或占位符密钥。
	HasSecret bool `json:"has_secret"`
	// Enabled 指示是否启用。
	Enabled bool `json:"enabled"`
	// HeaderNames 是已配置自定义请求头的名称列表（不含头值）。
	HeaderNames []string `json:"header_names"`
	// Format 是发送格式（如 json、telegram）。
	Format string `json:"format,omitempty"`
	// TelegramChatID 是 Telegram 发送格式使用的目标 chat_id。
	TelegramChatID string `json:"telegram_chat_id,omitempty"`
	// TelegramKeyboard 是可选的 Telegram inline keyboard JSON。
	TelegramKeyboard json.RawMessage `json:"telegram_keyboard,omitempty"`
	// CreatedAt 是创建 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是最后更新 UTC 时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// WebhookListResponse 描述 GET /v1/ops/webhooks 的响应体。
type WebhookListResponse struct {
	// Webhooks 是全部出站 Webhook 列表。
	Webhooks []Webhook `json:"webhooks"`
}

// WebhookUpsertRequest 描述创建或更新出站 Webhook 的请求体。
type WebhookUpsertRequest struct {
	// ID 在更新时指定目标 ID，创建时可留空由服务端生成。
	ID string `json:"id,omitempty"`
	// Target 是通知目标。
	Target string `json:"target,omitempty"`
	// URL 是接收地址。
	URL string `json:"url,omitempty"`
	// Secret 是签名密钥或 {secret} 占位符值。
	Secret string `json:"secret,omitempty"`
	// ClearSecret 为 true 时清除已保存密钥。
	ClearSecret bool `json:"clear_secret,omitempty"`
	// Headers 是自定义请求头键值对；为 nil 时更新路径保留原请求头。
	Headers map[string]string `json:"headers"`
	// Format 是发送格式。
	Format string `json:"format,omitempty"`
	// TelegramChatID 是 Telegram chat_id。
	TelegramChatID string `json:"telegram_chat_id,omitempty"`
	// TelegramKeyboard 是 Telegram inline keyboard JSON。
	TelegramKeyboard json.RawMessage `json:"telegram_keyboard,omitempty"`
	// Enabled 控制启用状态；为 nil 时更新路径保留原状态。
	Enabled *bool `json:"enabled,omitempty"`
}

// WebhookDeleteResponse 描述 DELETE /v1/ops/webhooks/{id} 成功后的响应体。
type WebhookDeleteResponse struct {
	// ID 是被删除的 Webhook ID。
	ID string `json:"id"`
	// Deleted 固定为 true。
	Deleted bool `json:"deleted"`
}

// WebhookTestResponse 描述 POST /v1/ops/webhooks/{id}/test 成功后的响应体。
type WebhookTestResponse struct {
	// ID 是测试的 Webhook ID。
	ID string `json:"id"`
	// OK 固定为 true。
	OK bool `json:"ok"`
}
