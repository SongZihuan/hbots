package gateapi

// ExecuteRequest 描述 POST /v1/command 与 POST /v1/query 的请求体。
type ExecuteRequest struct {
	// Pipeline 是待执行的流水线名称。
	Pipeline string `json:"pipeline"`
	// Inputs 是传递给流水线的输入参数对象。
	Inputs map[string]any `json:"inputs,omitempty"`
}

// ExecuteResponse 描述 POST /v1/command 与 POST /v1/query 的成功响应体。
type ExecuteResponse struct {
	// RunID 是异步执行时的运行实例 ID。
	RunID string `json:"run_id,omitempty"`
	// Status 是流水线执行状态（如 completed、pending、running、waiting、failed）。
	Status string `json:"status"`
	// Output 是流水线返回的输出对象。
	Output map[string]any `json:"output,omitempty"`
}

// HealthResponse 描述 GET /healthz 的响应体。
type HealthResponse struct {
	// Status 在内核就绪时为 ok，未就绪时为 not_ready。
	Status string `json:"status"`
	// Error 在未就绪时携带可读原因说明。
	Error string `json:"error,omitempty"`
}

// ErrorResponse 描述执行面 HTTP 接口返回的统一错误响应体。
type ErrorResponse struct {
	// Error 是面向调用方的错误描述文本。
	Error string `json:"error"`
}
