package tui

import (
	"context"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
)

// DaemonControl 查询与操控本机后台通知守护进程（daemon.sock）。
type DaemonControl interface {
	Status(ctx context.Context) (daemon.ServiceStatus, error)
	Start(ctx context.Context) (daemon.ServiceStatus, error)
	Stop(ctx context.Context) error
	Test(ctx context.Context) (daemon.TestResult, error)
}

// Ticket 复导出 [approval.ApprovalTicket]，供工作台调用方统一使用。
type Ticket = approval.ApprovalTicket

// WorkbenchAPI 复导出 [approval.WorkbenchAPI]。
type WorkbenchAPI = approval.WorkbenchAPI

// HTTPWorkbenchClient 复导出 [approval.HTTPWorkbenchClient]。
type HTTPWorkbenchClient = approval.HTTPWorkbenchClient

// AsyncCommandError 复导出 [approval.AsyncCommandError]。
type AsyncCommandError = approval.AsyncCommandError
