package service

import (
	"fmt"
	"strings"
)

// 工单状态、事件名称、时间格式与通用查询 SQL 常量。
const (
	StatusPending, StatusApproved, StatusRejected = "pending", "approved", "rejected"
	eventApproved, eventRejected, timeLayout      = "ticket.approved", "ticket.rejected", "2006-01-02T15:04:05.000000000Z"
	selectTicket                                  = `SELECT id, approver_role, summary, snapshot, status, decided_by, decision_note, created_at, updated_at FROM tickets`
)

// Config 是审批工单服务的纯 Go 配置。
type Config struct{ DBPath string }

// Validate 校验审批工单配置的不变式。
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
