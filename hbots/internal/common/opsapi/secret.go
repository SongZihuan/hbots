package opsapi

// SecretPublicKeyResponse 描述 GET /v1/ops/secrets/public-key 的响应体。
type SecretPublicKeyResponse struct {
	// Algorithm 是密钥封装算法名称。
	Algorithm string `json:"algorithm"`
	// PublicKey 是 Base64 编码的服务端公钥。
	PublicKey string `json:"public_key"`
}

// SecretListResponse 描述 GET /v1/ops/secrets 的响应体。
type SecretListResponse struct {
	// Secrets 是当前已存储的密钥名列表。
	Secrets []string `json:"secrets"`
}

// SetSecretRequest 描述 PUT /v1/ops/secrets/{name} 的请求体。
type SetSecretRequest struct {
	// Sealed 是使用服务端公钥封装后的密文（Base64）。
	Sealed string `json:"sealed"`
}

// SetSecretResponse 描述 PUT /v1/ops/secrets/{name} 成功后的响应体。
type SetSecretResponse struct {
	// Name 是写入的密钥名称。
	Name string `json:"name"`
}

// DeleteSecretResponse 描述 DELETE /v1/ops/secrets/{name} 成功后的响应体。
type DeleteSecretResponse struct {
	// Name 是删除的密钥名称。
	Name string `json:"name"`
	// Deleted 固定为 true。
	Deleted bool `json:"deleted"`
}
