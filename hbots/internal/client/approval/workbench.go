package approval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	clientgw "github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

// ApprovalTicket 镜像 ticket.list / ticket.get / ticket.approve / ticket.reject 返回的审批工单记录。
type ApprovalTicket struct {
	ID           string         `json:"id"`
	Status       string         `json:"status"`
	ApproverRole string         `json:"approver_role,omitempty"`
	Summary      string         `json:"summary,omitempty"`
	DecidedBy    string         `json:"decided_by,omitempty"`
	DecisionNote string         `json:"decision_note,omitempty"`
	Snapshot     map[string]any `json:"snapshot,omitempty"`
}

// WorkbenchAPI 定义审批工作台所需的工单与通知收件箱操作接口。
type WorkbenchAPI interface {
	ListPendingTickets(ctx context.Context) ([]ApprovalTicket, error)
	GetTicket(ctx context.Context, id string) (ApprovalTicket, error)
	ApproveTicket(ctx context.Context, id, note string) (ApprovalTicket, error)
	RejectTicket(ctx context.Context, id, note string) (ApprovalTicket, error)
	ListInbox(ctx context.Context) ([]InboxItem, error)
}

// AsyncCommandError 表示服务端已接受异步命令请求但尚未产生终态结果。
type AsyncCommandError struct {
	Pipeline string
	Status   string
	RunID    string
}

// Error 返回异步命令已提交的中文提示信息。
func (e *AsyncCommandError) Error() string {
	status := cmp.Or(strings.TrimSpace(e.Status), "pending")
	if runID := strings.TrimSpace(e.RunID); runID != "" {
		return fmt.Sprintf("流水线 %s 请求已提交（run_id=%s，status=%s），正在后台异步执行，请按 r 刷新查看最终结果", e.Pipeline, runID, status)
	}
	return fmt.Sprintf("流水线 %s 请求已提交（status=%s），正在后台异步执行，请按 r 刷新查看最终结果", e.Pipeline, status)
}

// HTTPWorkbenchClient 基于底层 client/gateway 协议客户端实现 [WorkbenchAPI]。
type HTTPWorkbenchClient struct {
	API                             *clientgw.Client
	Token, NotifyPipeline, NotifyTo string
}

// NewHTTPWorkbenchClient 根据连接参数构造 [*HTTPWorkbenchClient]。
func NewHTTPWorkbenchClient(baseURL, token string, timeout time.Duration, notifyPipeline, notifyTo string) *HTTPWorkbenchClient {
	return &HTTPWorkbenchClient{
		API:            clientgw.New(clientgw.Config{BaseURL: baseURL, Token: token, Timeout: timeout}),
		Token:          token,
		NotifyPipeline: notifyPipeline,
		NotifyTo:       notifyTo,
	}
}

// ListPendingTickets 查询所有处于 pending 状态的审批工单。
func (c *HTTPWorkbenchClient) ListPendingTickets(ctx context.Context) ([]ApprovalTicket, error) {
	var out struct {
		Tickets []ApprovalTicket `json:"tickets"`
	}
	err := c.call(ctx, false, "ticket.list", map[string]any{"status": "pending"}, &out)
	return out.Tickets, err
}

// GetTicket 查询指定工单详情。
func (c *HTTPWorkbenchClient) GetTicket(ctx context.Context, id string) (ApprovalTicket, error) {
	return c.callTicket(ctx, false, "ticket.get", map[string]any{"id": id})
}

// ApproveTicket 批准指定审批工单。
func (c *HTTPWorkbenchClient) ApproveTicket(ctx context.Context, id, note string) (ApprovalTicket, error) {
	return c.callTicket(ctx, true, "ticket.approve", map[string]any{"id": id, "note": note})
}

// RejectTicket 驳回指定审批工单。
func (c *HTTPWorkbenchClient) RejectTicket(ctx context.Context, id, note string) (ApprovalTicket, error) {
	return c.callTicket(ctx, true, "ticket.reject", map[string]any{"id": id, "note": note})
}

// ListInbox 拉取全部通知收件箱条目。
func (c *HTTPWorkbenchClient) ListInbox(ctx context.Context) ([]InboxItem, error) {
	if c == nil || c.API == nil {
		return nil, fmt.Errorf("缺少服务端 HTTP 客户端")
	}
	cl := &HTTPInboxClient{
		API:      c.API,
		Pipeline: cmp.Or(strings.TrimSpace(c.NotifyPipeline), DefaultNotifyPipeline),
		To:       c.NotifyTo,
		Token:    c.Token,
	}
	return cl.PullUnread(ctx, 0)
}

// callTicket 执行工单查询或审批命令并解码为 [ApprovalTicket]。
func (c *HTTPWorkbenchClient) callTicket(ctx context.Context, isCmd bool, pipeline string, inputs map[string]any) (ApprovalTicket, error) {
	var out ApprovalTicket
	return out, c.call(ctx, isCmd, pipeline, inputs, &out)
}

// call 发送查询或命令请求，区分同步终态、异步接受态与业务失败。
func (c *HTTPWorkbenchClient) call(ctx context.Context, isCmd bool, pipeline string, inputs map[string]any, dst any) error {
	if c == nil || c.API == nil {
		return fmt.Errorf("缺少服务端 HTTP 客户端")
	}
	fn := c.API.Query
	if isCmd {
		fn = c.API.Command
	}
	resp, err := fn(ctx, pipeline, inputs)
	if err != nil {
		return c.formatErr(pipeline, err)
	}
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s 返回异常响应", pipeline)
	}
	var env struct {
		RunID  string          `json:"run_id"`
		Status string          `json:"status"`
		Output json.RawMessage `json:"output"`
	}
	if len(strings.TrimSpace(string(resp.Body))) > 0 {
		if err := resp.Decode(&env); err != nil {
			return fmt.Errorf("解析 %s 响应失败: %w", pipeline, err)
		}
	} else if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("解析 %s 响应失败: 响应体为空", pipeline)
	}
	status := strings.ToLower(strings.TrimSpace(env.Status))
	if status == "failed" {
		return fmt.Errorf("流水线执行失败（%s）", pipeline)
	}
	if resp.StatusCode == http.StatusAccepted || (status != "" && status != "completed" && status != "ok") {
		return &AsyncCommandError{
			Pipeline: pipeline,
			Status:   cmp.Or(status, "pending"),
			RunID:    strings.TrimSpace(env.RunID),
		}
	}
	if dst != nil && len(env.Output) > 0 && string(env.Output) != "null" {
		if err := json.Unmarshal(env.Output, dst); err != nil {
			return fmt.Errorf("解析 %s 输出失败: %w", pipeline, err)
		}
	}
	return nil
}

// formatErr 将底层 HTTP 或网关错误格式化为脱敏的中文错误信息。
func (c *HTTPWorkbenchClient) formatErr(pipeline string, err error) error {
	var apiErr *clientgw.APIError
	if errors.As(err, &apiErr) {
		var body struct {
			Error string `json:"error"`
		}
		detail := strings.TrimSpace(string(apiErr.Body))
		if json.Unmarshal(apiErr.Body, &body) == nil && strings.TrimSpace(body.Error) != "" {
			detail = strings.TrimSpace(body.Error)
		}
		return fmt.Errorf("%s 失败（HTTP %d）: %s", pipeline, apiErr.StatusCode, redactToken(detail, c.Token))
	}
	return fmt.Errorf("%s 请求失败: %s", pipeline, redactToken(err.Error(), c.Token))
}
