package opsapi

// Pipeline 描述 Ops 控制面返回的单条流水线元信息与可选脚本内容。
type Pipeline struct {
	// Name 是流水线名称。
	Name string `json:"name"`
	// Kind 是流水线类型（query 或 command）。
	Kind string `json:"kind"`
	// Mode 是执行模式（sync 或 async）。
	Mode string `json:"mode"`
	// FileName 是流水线在目录中的文件名。
	FileName string `json:"file_name,omitempty"`
	// Content 是流水线 Starlark 源码（详情接口返回）。
	Content string `json:"content,omitempty"`
}

// PipelineListResponse 描述 GET /v1/ops/pipelines 的响应体。
type PipelineListResponse struct {
	// Pipelines 是当前已加载的流水线列表。
	Pipelines []Pipeline `json:"pipelines"`
}

// CheckPipelineRequest 描述 POST /v1/ops/pipelines/check 的请求体。
type CheckPipelineRequest struct {
	// Name 是期望的流水线名称（可选）。
	Name string `json:"name"`
	// FileName 是源文件名（可选，用于错误定位）。
	FileName string `json:"file_name"`
	// Content 是待校验的 Starlark 脚本源码。
	Content string `json:"content"`
}

// CheckPipelineResponse 描述 POST /v1/ops/pipelines/check 校验通过时的响应体。
type CheckPipelineResponse struct {
	// Valid 表示校验是否通过。
	Valid bool `json:"valid"`
	// Pipeline 是解析后的流水线元信息。
	Pipeline Pipeline `json:"pipeline"`
}

// PushPipelineRequest 描述 PUT /v1/ops/pipelines/{name} 的请求体。
type PushPipelineRequest struct {
	// Content 是待写入并热加载的 Starlark 脚本源码。
	Content string `json:"content"`
}

// DeletePipelineResponse 描述 DELETE /v1/ops/pipelines/{name} 成功后的响应体。
type DeletePipelineResponse struct {
	// Name 是被删除的流水线名称。
	Name string `json:"name"`
	// Deleted 固定为 true。
	Deleted bool `json:"deleted"`
}

// PipelineErrorResponse 描述流水线语法或声明校验失败时的结构化错误响应。
type PipelineErrorResponse struct {
	// Valid 在 check 接口失败时置为 false。
	Valid *bool `json:"valid,omitempty"`
	// Error 是完整错误描述。
	Error string `json:"error"`
	// Reason 是解析出的简明失败原因。
	Reason string `json:"reason,omitempty"`
	// File 是出错文件名。
	File string `json:"file,omitempty"`
	// Line 是出错行号（1-based）。
	Line int `json:"line,omitempty"`
	// Column 是出错列号（1-based）。
	Column int `json:"column,omitempty"`
}

// PipelineReloadErrorResponse 描述热重载失败及回滚状态的结构化错误响应。
type PipelineReloadErrorResponse struct {
	// Error 是总体错误描述。
	Error string `json:"error"`
	// RolledBack 指示磁盘文件与内存态是否均已成功回滚。
	RolledBack bool `json:"rolled_back"`
	// RollbackStatus 取值为 rolled_back、partial 或 failed。
	RollbackStatus string `json:"rollback_status"`
	// ReloadError 是首次热重载失败原因。
	ReloadError string `json:"reload_error"`
	// RollbackError 是回滚阶段失败原因（仅失败或部分失败时出现）。
	RollbackError string `json:"rollback_error,omitempty"`
}
