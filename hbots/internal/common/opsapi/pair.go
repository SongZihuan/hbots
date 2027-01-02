package opsapi

import "time"

// PairIssueRequest 描述本机控制面 POST /pair 的配对码签发请求。
type PairIssueRequest struct {
	// Recover 为空表示首次管理员引导配对；非空时指定待恢复的管理员用户名或 ID。
	Recover string `json:"recover,omitempty"`
	// RevokeOld 在恢复模式下为 true 时，兑换成功后吊销该管理员的旧令牌。
	RevokeOld bool `json:"revoke_old,omitempty"`
}

// PairIssueResponse 描述本机控制面 POST /pair 返回的一次性配对码信息。
type PairIssueResponse struct {
	// Code 是仅保留在服务端内存中的一次性配对码明文。
	Code string `json:"code"`
	// Mode 为 bootstrap 或 recover。
	Mode string `json:"mode"`
	// ExpiresAt 是配对码过期 UTC 时间。
	ExpiresAt time.Time `json:"expires_at"`
	// UserID 是恢复模式下绑定的目标管理员 ID。
	UserID string `json:"user_id,omitempty"`
	// UserName 是恢复模式下绑定的目标管理员名称。
	UserName string `json:"user_name,omitempty"`
	// RevokeOld 指示兑换成功后是否吊销目标管理员旧令牌。
	RevokeOld bool `json:"revoke_old,omitempty"`
}

// PairRedeemRequest 描述 POST /v1/ops/pair 的配对码兑换请求。
type PairRedeemRequest struct {
	// Code 是一次性配对码。
	Code string `json:"code"`
	// Name 是首次引导配对时可选的管理员名称，为空时默认 admin。
	Name string `json:"name,omitempty"`
}

// PairRedeemResponse 描述 POST /v1/ops/pair 成功兑换后的管理员凭据响应。
type PairRedeemResponse struct {
	// User 是关联的管理员用户信息。
	User User `json:"user"`
	// Token 是新签发的管理员令牌明文（仅本次返回）。
	Token string `json:"token"`
	// TokenID 是新签发令牌的标识符。
	TokenID string `json:"token_id"`
	// CreatedAt 是新签发令牌的创建 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// RevokedOldTokens 是恢复模式下实际吊销的旧令牌数量。
	RevokedOldTokens int `json:"revoked_old_tokens,omitempty"`
}
