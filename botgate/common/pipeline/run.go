package pipeline

import (
	"context"
	"time"
)

// RunStatus 表示一次流水线运行的生命周期状态。
type RunStatus string

const (
	// RunPending 表示运行已创建但尚未开始执行。
	RunPending RunStatus = "pending"
	// RunRunning 表示运行正在执行中。
	RunRunning RunStatus = "running"
	// RunWaiting 表示运行正在等待定时器或外部事件。
	RunWaiting RunStatus = "waiting"
	// RunCompleted 表示运行已成功完成。
	RunCompleted RunStatus = "completed"
	// RunCancelled 表示运行已被取消。
	RunCancelled RunStatus = "cancelled"
	// RunFailed 表示运行因错误而失败。
	RunFailed RunStatus = "failed"
)

// Run 表示一次 Pipeline 的持久化执行实例。
// ActorID 是从 vars.runner["actor_id"] 提取的不透明可选审计标签（例如由鉴权插件在 guard_* 中写入），
// 内核不对其赋予业务含义。
type Run struct {
	ID           string         `json:"id"`
	PipelineName string         `json:"pipeline_name"`
	ActorID      string         `json:"actor_id,omitempty"`
	Inputs       map[string]any `json:"inputs,omitempty"`
	Status       RunStatus      `json:"status"`
	Error        string         `json:"error,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// ExecuteRequest 是 Command 与 Query 执行共用的统一输入结构。
//   - Inputs：传递给流水线的普通请求参数；
//   - Secrets：入站凭证或令牌（如 Authorization token、Webhook 签名），
//     会注入到流水线的 secrets.runner 命名空间中供 guard_* 校验与审计使用。
type ExecuteRequest struct {
	PipelineName string            `json:"pipeline"`
	Inputs       map[string]any    `json:"inputs,omitempty"`
	Secrets      map[string]string `json:"-"`
}

// ExecuteResult 是 Command 与 Query 执行共用的统一返回结构。
type ExecuteResult struct {
	RunID  string         `json:"run_id,omitempty"`
	Status RunStatus      `json:"status"`
	Output map[string]any `json:"output,omitempty"`
}

// Gate 是 BotGate 调度层的统一入站契约，仅包含 Command 与 Query 两个原语。
type Gate interface {
	Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error)
	Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error)
}
