package flow

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// SignalEvent 是异步工作流等待外部事件时使用的信号名称。
const SignalEvent = "event.received"

// Event 表示路由给等待中工作流的外部事件或系统信号。
type Event struct {
	Name     string         `json:"name"`
	MatchKey string         `json:"match_key"`
	Payload  map[string]any `json:"payload,omitempty"`
}

// RunRequest 是统一编排入口 Engine.Run 的输入参数。
type RunRequest struct {
	Pipeline *pipeline.Pipeline
	Inputs   map[string]any
	Secrets  map[string]string
}

// Engine 定义同步与异步统一的编排引擎接口。
type Engine interface {
	// Run 根据流水线声明的执行模式执行 query、同步 command 或异步 command。
	// 同步路径返回 RunCompleted 与 Output；异步路径返回 RunPending 与 RunID。
	Run(ctx context.Context, req RunRequest) (*pipeline.ExecuteResult, error)
	// Serve 启动持久化异步工作流 Worker、关闭 Ready 通道并阻塞至 ctx 取消，返回前等待在途工作流排空。
	Serve(ctx context.Context) error
	// Ready 返回在持久化异步工作流 Worker 启动完成后关闭的通道。
	Ready() <-chan struct{}
	// Close 释放底层存储与连接资源。
	Close() error
	// SignalRun 向指定运行实例投递外部信号。
	SignalRun(ctx context.Context, runID string, signalName string, payload any) error
	// MatchEvent 按事件名与匹配键查找等待中的运行并投递信号，返回成功唤醒数量。
	MatchEvent(event Event) int
	// CancelRun 取消指定运行实例并清理事件监听。
	CancelRun(ctx context.Context, runID string, reason string) error
}
