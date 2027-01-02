package opsapi

import "time"

// SealAlgorithm 是客户端使用服务端公钥密封密钥时约定的信封加密算法标识。
const SealAlgorithm = "x25519-hkdf-sha256-aes-256-gcm"

// ErrorResponse 描述 Ops HTTP 控制面返回的统一错误响应体。
type ErrorResponse struct {
	// Error 是面向调用方的错误说明。
	Error string `json:"error"`
}

// StatusResponse 描述 GET /v1/ops/status 的响应体。
type StatusResponse struct {
	// Status 是服务端运行状态，正常为 running。
	Status string `json:"status"`
	// Version 是服务端构建版本号。
	Version string `json:"version"`
	// StartedAt 是服务端启动 UTC 时间。
	StartedAt time.Time `json:"started_at"`
	// Addr 是主监听地址。
	Addr string `json:"addr"`
	// OpsAddr 是独立 Ops 监听地址；未拆分时为空。
	OpsAddr string `json:"ops_addr,omitempty"`
	// SealPublicKey 是服务端 X25519 密封加密公钥（Base64）；密钥库不可用时为空。
	SealPublicKey string `json:"seal_public_key,omitempty"`
}
