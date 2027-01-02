package opsapi

import "time"

// User 描述 Ops 控制面返回的用户基本信息。
type User struct {
	// ID 是用户唯一标识。
	ID string `json:"id"`
	// Name 是用户名。
	Name string `json:"name"`
	// Status 是用户状态（如 active、frozen）。
	Status string `json:"status"`
	// Roles 是用户拥有的角色列表。
	Roles []string `json:"roles"`
}

// UserListResponse 描述 GET /v1/ops/users 的响应体。
type UserListResponse struct {
	// Users 是全部用户列表。
	Users []User `json:"users"`
}

// CreateUserRequest 描述 POST /v1/ops/users 的请求体。
type CreateUserRequest struct {
	// Name 是新用户名。
	Name string `json:"name"`
	// Roles 是初始角色列表。
	Roles []string `json:"roles"`
}

// SetUserRolesRequest 描述 PUT /v1/ops/users/{id}/roles 的请求体。
type SetUserRolesRequest struct {
	// Roles 是更新后的完整角色列表。
	Roles []string `json:"roles"`
}

// TokenInfo 描述不含明文的用户令牌元信息。
type TokenInfo struct {
	// ID 是令牌唯一标识。
	ID string `json:"id"`
	// UserID 是所属用户 ID。
	UserID string `json:"user_id"`
	// CreatedAt 是签发 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// Revoked 表示该令牌是否已被吊销。
	Revoked bool `json:"revoked"`
}

// TokenListResponse 描述 GET /v1/ops/users/{id}/tokens 的响应体。
type TokenListResponse struct {
	// Tokens 是目标用户的令牌元信息列表。
	Tokens []TokenInfo `json:"tokens"`
}

// IssuedTokenResponse 描述 POST /v1/ops/users/{id}/tokens 签发后的响应体。
type IssuedTokenResponse struct {
	TokenInfo
	// Token 是新签发的明文令牌（仅本次返回）。
	Token string `json:"token"`
}

// RevokeTokenResponse 描述 DELETE /v1/ops/users/{id}/tokens/{token_id} 的响应体。
type RevokeTokenResponse struct {
	// ID 是被吊销的令牌 ID。
	ID string `json:"id"`
	// UserID 是所属用户 ID。
	UserID string `json:"user_id"`
	// Revoked 固定为 true。
	Revoked bool `json:"revoked"`
}

// IssueOAuthGrantRequest 描述 POST /v1/ops/oauth/grants 的请求体。
type IssueOAuthGrantRequest struct {
	// User 是目标用户名或用户 ID。
	User string `json:"user"`
}

// OAuthGrant 描述一次性 OAuth 授权码信息。
type OAuthGrant struct {
	// Code 是一次性授权码明文。
	Code string `json:"code"`
	// UserID 是绑定用户 ID。
	UserID string `json:"user_id"`
	// Username 是绑定用户名。
	Username string `json:"username"`
	// ExpiresAt 是过期 UTC 时间。
	ExpiresAt time.Time `json:"expires_at"`
}

// OAuthSession 描述用户的活跃 OAuth 会话摘要（不含明文令牌）。
type OAuthSession struct {
	// FamilyID 是会话刷新令牌族标识。
	FamilyID string `json:"family_id"`
	// ClientID 是 OAuth 客户端 ID。
	ClientID string `json:"client_id"`
	// UserID 是所属用户 ID。
	UserID string `json:"user_id"`
	// Resource 是授权目标资源标识。
	Resource string `json:"resource"`
	// Scope 是授权范围。
	Scope string `json:"scope"`
	// CreatedAt 是会话创建 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// ExpiresAt 是会话过期 UTC 时间。
	ExpiresAt time.Time `json:"expires_at"`
}

// OAuthSessionListResponse 描述 GET /v1/ops/users/{id}/oauth/sessions 的响应体。
type OAuthSessionListResponse struct {
	// Sessions 是活跃会话列表。
	Sessions []OAuthSession `json:"sessions"`
}

// RevokeOAuthSessionResponse 描述 DELETE /v1/ops/users/{id}/oauth/sessions/{family_id} 的响应体。
type RevokeOAuthSessionResponse struct {
	// UserID 是目标用户 ID。
	UserID string `json:"user_id"`
	// FamilyID 是被吊销的会话族 ID。
	FamilyID string `json:"family_id"`
	// Revoked 固定为 true。
	Revoked bool `json:"revoked"`
}
