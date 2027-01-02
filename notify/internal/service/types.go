package service

import "context"

// RoleResolver 将角色名展开为所属用户 ID 列表。
type RoleResolver func(context.Context, string) ([]string, error)

// Message 描述一次待发送的通知消息。
type Message struct {
	To, Kind string
	Payload  map[string]any
	Actions  any
}

// Item 表示持久化在收件箱中的单条通知记录。
type Item struct {
	Seq     int64          `json:"seq"`
	To      string         `json:"to"`
	UserID  string         `json:"user_id,omitempty"`
	Role    string         `json:"role,omitempty"`
	Kind    string         `json:"kind"`
	Payload map[string]any `json:"payload,omitempty"`
	Actions []Action       `json:"actions,omitempty"`
	Read    bool           `json:"read"`

	lead bool // 同一次 Send 写入的首条记录，用于触发持久化 Webhook 投递
}

// ListQuery 指定收件箱消息查询的过滤条件与游标。
type ListQuery struct {
	UserID, Role string
	Roles        []string
	SinceSeq     int64
}

// WebhookFailure 记录一次出站 Webhook 投递失败事件。
type WebhookFailure struct{ URL, To, Kind, Error string }
