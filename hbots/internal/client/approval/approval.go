package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	clientgw "github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

// 分页拉取通知收件箱的每页条数与最大翻页次数上限。
const (
	pageLimit = 50
	maxPages  = 40
)

// Ticket 描述通知收件箱中提取并经权威状态叠加后的 PR 审批工单视图。
type Ticket struct {
	MessageID, FlowID, Repo, Title, HTMLURL, LockedHeadSHA, MergeMethod, Status, ChecksSummary string
	Requester, Approver, Mode                                                                  string
	PRNumber, ChangedFiles, Additions, Deletions                                               int
}

// Flow 描述服务端 githubflow.* 查询或命令返回的权威审批流状态。
type Flow struct {
	FlowID, Status, Reason, HeadSHA, MergeMethod, Owner, Repo, Requester, Approver, Mode string
	PRNumber                                                                             int
}

// Inbox 包含过滤并校验后的待办审批工单列表及可选告警信息。
type Inbox struct {
	Tickets []Ticket
	Warning string
}

// Client 通过底层 client/gateway 协议客户端访问审批流与通知接口。
type Client struct {
	api   *clientgw.Client
	token string
	url   string
}

// New 构造面向指定服务端地址与用户令牌的审批客户端。
func New(gatewayURL, token string) *Client {
	return &Client{
		api: clientgw.New(clientgw.Config{
			BaseURL: gatewayURL,
			Token:   token,
			Timeout: 2 * time.Minute,
		}),
		token: token,
		url:   gatewayURL,
	}
}

// GatewayURL 返回当前客户端绑定的服务端地址。
func (c *Client) GatewayURL() string { return c.url }

// Open 读取客户端配置文件并构造审批客户端；gatewayURL 非空时覆写配置文件地址。
func Open(configPath, gatewayURL string) (*Client, error) {
	path, err := config.ResolvePath(configPath)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	if u := strings.TrimSpace(gatewayURL); u != "" {
		cfg.GatewayURL = u
	}
	if strings.TrimSpace(cfg.AccessToken) == "" {
		return nil, fmt.Errorf("客户端配置缺少 access_token")
	}
	return New(cfg.GatewayURL, cfg.AccessToken), nil
}

// Healthz 检查服务端 /healthz 连通性。
func (c *Client) Healthz(ctx context.Context) error { _, err := c.api.Healthz(ctx); return err }

// PullTickets 拉取并校验当前待办 PR 审批工单列表。
func (c *Client) PullTickets(ctx context.Context) ([]Ticket, error) {
	inbox, err := c.PullInbox(ctx)
	return inbox.Tickets, err
}

// PullInbox 分页拉取通知并与权威 githubflow.get 状态交叉校验，返回可操作工单与告警。
func (c *Client) PullInbox(ctx context.Context) (Inbox, error) {
	raw, err := c.pullAll(ctx)
	if err != nil {
		return Inbox{}, err
	}
	groups := map[string][]Ticket{}
	var order []string
	for _, ticket := range raw {
		if _, ok := groups[ticket.FlowID]; !ok {
			order = append(order, ticket.FlowID)
		}
		groups[ticket.FlowID] = append(groups[ticket.FlowID], ticket)
	}
	var kept []Ticket
	var warns []string
	for i := len(order) - 1; i >= 0; i-- {
		flowID := order[i]
		flow, err := c.GetFlow(ctx, flowID)
		if err != nil || flow.Status == "" {
			warns = append(warns, fmt.Sprintf("%s 状态查询失败", flowID))
			continue
		}
		ticket, ok := latestMatching(groups[flowID], flow)
		if !ok {
			warns = append(warns, fmt.Sprintf("%s 通知与权威工单不一致，已丢弃", flowID))
			continue
		}
		ticket = ApplyFlow(ticket, flow)
		if actionable(ticket.Status) {
			kept = append(kept, ticket)
		}
	}
	return Inbox{Tickets: kept, Warning: strings.Join(warns, "；")}, nil
}

// latestMatching 返回同一审批流下最新一条与权威状态一致的通知工单。
func latestMatching(tickets []Ticket, flow Flow) (Ticket, bool) {
	for i := len(tickets) - 1; i >= 0; i-- {
		if ticketMatchesFlow(tickets[i], flow) {
			return tickets[i], true
		}
	}
	return Ticket{}, false
}

// pullAll 分页拉取并去重全部 PR 审批通知条目。
func (c *Client) pullAll(ctx context.Context) ([]Ticket, error) {
	after := ""
	seenMsg := map[string]bool{}
	var tickets []Ticket
	for page := 0; page < maxPages; page++ {
		inputs := map[string]any{"limit": pageLimit}
		if after != "" {
			inputs["after"] = after
		}
		out, err := c.exec(ctx, false, "notify.pull", inputs)
		if err != nil {
			return nil, err
		}
		msgs := parseMessages(out)
		if len(msgs) == 0 {
			break
		}
		for _, ticket := range msgs {
			if ticket.MessageID != "" {
				if seenMsg[ticket.MessageID] {
					return tickets, nil
				}
				seenMsg[ticket.MessageID] = true
				after = ticket.MessageID
			}
			if ticket.FlowID == "" {
				continue
			}
			tickets = append(tickets, ticket)
		}
		if len(msgs) < pageLimit {
			break
		}
	}
	return tickets, nil
}

// GetFlow 查询指定审批流的权威状态。
func (c *Client) GetFlow(ctx context.Context, id string) (Flow, error) {
	return c.flow(ctx, false, "githubflow.get", id, "")
}

// Approve 批准指定审批流。
func (c *Client) Approve(ctx context.Context, id, reason string) (Flow, error) {
	return c.flow(ctx, true, "githubflow.approve", id, reason)
}

// Reject 驳回指定审批流并记录驳回原因。
func (c *Client) Reject(ctx context.Context, id, reason string) (Flow, error) {
	return c.flow(ctx, true, "githubflow.reject", id, reason)
}

// flow 调用 githubflow.* 查询或命令并将输出映射为 [Flow]。
func (c *Client) flow(ctx context.Context, command bool, pipeline, id, reason string) (Flow, error) {
	in := map[string]any{"flow_id": id}
	if command {
		in["reason"] = reason
	}
	out, err := c.exec(ctx, command, pipeline, in)
	if err != nil {
		return Flow{}, err
	}
	flow := Flow{
		FlowID:      asString(out["flow_id"]),
		Status:      asString(out["status"]),
		Reason:      asString(out["reason"]),
		HeadSHA:     asString(out["head_sha"]),
		MergeMethod: asString(out["merge_method"]),
		Owner:       asString(out["owner"]),
		Repo:        asString(out["repo"]),
		Requester:   asString(out["requester"]),
		Approver:    asString(out["approver"]),
		Mode:        asString(out["mode"]),
		PRNumber:    asInt(out["pr_number"]),
	}
	if flow.FlowID == "" {
		flow.FlowID = id
	}
	return flow, nil
}

// exec 通过底层网关客户端执行命令或查询流水线并解码输出映射。
func (c *Client) exec(ctx context.Context, command bool, pipeline string, inputs map[string]any) (map[string]any, error) {
	var (
		resp *clientgw.Response
		err  error
	)
	if command {
		resp, err = c.api.Command(ctx, pipeline, inputs)
	} else {
		resp, err = c.api.Query(ctx, pipeline, inputs)
	}
	if err != nil {
		return nil, err
	}
	res, err := resp.DecodeExecute()
	if err != nil {
		return nil, err
	}
	if res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

// parseMessages 将 notify.pull 返回的消息数组解析为工单切片。
func parseMessages(out map[string]any) []Ticket {
	raw, _ := json.Marshal(out["messages"])
	var msgs []struct {
		ID, Kind string
		Payload  map[string]any
	}
	_ = json.Unmarshal(raw, &msgs)
	var tickets []Ticket
	for _, msg := range msgs {
		p := msg.Payload
		t := Ticket{
			MessageID:     msg.ID,
			FlowID:        asString(p["flow_id"]),
			Repo:          asString(p["repo"]),
			Title:         asString(p["title"]),
			HTMLURL:       asString(p["html_url"]),
			LockedHeadSHA: asString(p["locked_head_sha"]),
			MergeMethod:   asString(p["merge_method"]),
			ChecksSummary: formatChecks(p["checks_summary"]),
			PRNumber:      asInt(p["pr_number"]),
			ChangedFiles:  asInt(p["changed_files"]),
			Additions:     asInt(p["additions"]),
			Deletions:     asInt(p["deletions"]),
		}
		if msg.Kind != "pr_release_approval" {
			t.FlowID = ""
		}
		tickets = append(tickets, t)
	}
	return tickets
}

// ticketMatchesFlow 校验通知工单快照的关键字段是否与权威审批流一致。
func ticketMatchesFlow(ticket Ticket, flow Flow) bool {
	if flow.FlowID != "" && ticket.FlowID != flow.FlowID {
		return false
	}
	if ticket.PRNumber != 0 && flow.PRNumber != 0 && ticket.PRNumber != flow.PRNumber {
		return false
	}
	if ticket.LockedHeadSHA != "" && flow.HeadSHA != "" && !strings.EqualFold(ticket.LockedHeadSHA, flow.HeadSHA) {
		return false
	}
	if ticket.MergeMethod != "" && flow.MergeMethod != "" && ticket.MergeMethod != flow.MergeMethod {
		return false
	}
	if ticket.Repo != "" {
		full := flow.FullName()
		if full != "" && ticket.Repo != full && ticket.Repo != flow.Repo {
			return false
		}
	}
	return true
}

// ApplyFlow 将权威 githubflow.get 字段覆盖到通知工单上；锁定快照字段始终以权威值为准。
func ApplyFlow(ticket Ticket, flow Flow) Ticket {
	ticket.FlowID = flow.FlowID
	ticket.Status = flow.Status
	ticket.LockedHeadSHA = flow.HeadSHA
	ticket.MergeMethod = flow.MergeMethod
	ticket.PRNumber = flow.PRNumber
	if full := flow.FullName(); full != "" {
		ticket.Repo = full
	}
	if flow.Requester != "" {
		ticket.Requester = flow.Requester
	}
	if flow.Approver != "" {
		ticket.Approver = flow.Approver
	}
	if flow.Mode != "" {
		ticket.Mode = flow.Mode
	}
	return ticket
}

// FullName 返回 owner/repo 形式的仓库全名；缺少 owner 时仅返回 repo。
func (f Flow) FullName() string {
	if f.Owner != "" && f.Repo != "" {
		return f.Owner + "/" + f.Repo
	}
	return f.Repo
}

// actionable 报告审批流状态是否仍需要人工关注或处理。
func actionable(status string) bool {
	return status == "pending" || status == "approved" || status == "settling"
}

// formatChecks 将检查汇总字段格式化为单行可读摘要。
func formatChecks(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, 3)
	if s := asString(m["verdict"]); s != "" {
		parts = append(parts, s)
	}
	if n := asInt(m["check_count"]); n > 0 {
		parts = append(parts, fmt.Sprintf("%d checks", n))
	}
	if fails := failureNames(m["failures"]); fails != "" {
		parts = append(parts, "失败: "+fails)
	}
	return strings.Join(parts, " · ")
}

// failureNames 提取失败检查项的名称列表并以逗号拼接。
func failureNames(v any) string {
	raw, _ := json.Marshal(v)
	var items []map[string]any
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		name := asString(item["name"])
		if name == "" {
			name = asString(item["Name"])
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

// asString 将任意值安全断言为字符串，失败时返回空串。
func asString(v any) string { s, _ := v.(string); return s }

// asInt 将 JSON float64 或 int 安全转换为 int。
func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}
