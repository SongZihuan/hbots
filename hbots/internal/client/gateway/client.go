// Package gateway is the human-side BotGate HTTP client. It never opens server databases
// and talks to the gateway only through the public HTTP API.
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
)

const (
	pageLimit = 50
	maxPages  = 40
)

type Ticket struct {
	MessageID, FlowID, Repo, Title, HTMLURL, LockedHeadSHA, MergeMethod, Status, ChecksSummary string
	Requester, Approver, Mode                                                                  string
	PRNumber, ChangedFiles, Additions, Deletions                                               int
}
type Flow struct {
	FlowID, Status, Reason, HeadSHA, MergeMethod, Owner, Repo, Requester, Approver, Mode string
	PRNumber                                                                             int
}
type Inbox struct {
	Tickets []Ticket
	Warning string
}
type Client struct {
	api   *httpClient
	token string
	url   string
}

func New(gatewayURL, token string) *Client {
	return &Client{api: newHTTPClient(gatewayURL, token, 2*time.Minute), token: token, url: gatewayURL}
}
func (c *Client) GatewayURL() string { return c.url }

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

func (c *Client) Healthz(ctx context.Context) error { _, err := c.api.Healthz(ctx); return err }

func (c *Client) PullTickets(ctx context.Context) ([]Ticket, error) {
	inbox, err := c.PullInbox(ctx)
	return inbox.Tickets, err
}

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

func latestMatching(tickets []Ticket, flow Flow) (Ticket, bool) {
	for i := len(tickets) - 1; i >= 0; i-- {
		if ticketMatchesFlow(tickets[i], flow) {
			return tickets[i], true
		}
	}
	return Ticket{}, false
}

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

func (c *Client) GetFlow(ctx context.Context, id string) (Flow, error) {
	return c.flow(ctx, false, "githubflow.get", id, "")
}
func (c *Client) Approve(ctx context.Context, id, reason string) (Flow, error) {
	return c.flow(ctx, true, "githubflow.approve", id, reason)
}
func (c *Client) Reject(ctx context.Context, id, reason string) (Flow, error) {
	return c.flow(ctx, true, "githubflow.reject", id, reason)
}

func (c *Client) flow(ctx context.Context, command bool, pipeline, id, reason string) (Flow, error) {
	in := map[string]any{"flow_id": id}
	if command {
		in["reason"] = reason
	}
	out, err := c.exec(ctx, command, pipeline, in)
	if err != nil {
		return Flow{}, err
	}
	flow := Flow{FlowID: asString(out["flow_id"]), Status: asString(out["status"]), Reason: asString(out["reason"]), HeadSHA: asString(out["head_sha"]), MergeMethod: asString(out["merge_method"]), Owner: asString(out["owner"]), Repo: asString(out["repo"]), Requester: asString(out["requester"]), Approver: asString(out["approver"]), Mode: asString(out["mode"]), PRNumber: asInt(out["pr_number"])}
	if flow.FlowID == "" {
		flow.FlowID = id
	}
	return flow, nil
}

func (c *Client) exec(ctx context.Context, command bool, pipeline string, inputs map[string]any) (map[string]any, error) {
	var resp *httpResponse
	var err error
	if command {
		resp, err = c.api.Command(ctx, pipeline, inputs)
	} else {
		resp, err = c.api.Query(ctx, pipeline, inputs)
	}
	if err != nil {
		return nil, err
	}
	var res executeResult
	if err := resp.Decode(&res); err != nil {
		return nil, err
	}
	if res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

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
		t := Ticket{MessageID: msg.ID, FlowID: asString(p["flow_id"]), Repo: asString(p["repo"]), Title: asString(p["title"]), HTMLURL: asString(p["html_url"]), LockedHeadSHA: asString(p["locked_head_sha"]), MergeMethod: asString(p["merge_method"]), ChecksSummary: formatChecks(p["checks_summary"]), PRNumber: asInt(p["pr_number"]), ChangedFiles: asInt(p["changed_files"]), Additions: asInt(p["additions"]), Deletions: asInt(p["deletions"])}
		if msg.Kind != "pr_release_approval" {
			t.FlowID = ""
		}
		tickets = append(tickets, t)
	}
	return tickets
}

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

// ApplyFlow overlays authoritative githubflow.get fields onto a notify ticket.
func ApplyFlow(ticket Ticket, flow Flow) Ticket {
	if flow.FlowID != "" {
		ticket.FlowID = flow.FlowID
	}
	if flow.Status != "" {
		ticket.Status = flow.Status
	}
	if flow.HeadSHA != "" {
		ticket.LockedHeadSHA = flow.HeadSHA
	}
	if flow.MergeMethod != "" {
		ticket.MergeMethod = flow.MergeMethod
	}
	if flow.PRNumber != 0 {
		ticket.PRNumber = flow.PRNumber
	}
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

func (f Flow) FullName() string {
	if f.Owner != "" && f.Repo != "" {
		return f.Owner + "/" + f.Repo
	}
	return f.Repo
}

func actionable(status string) bool {
	return status == "pending" || status == "approved" || status == "settling"
}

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

func failureNames(v any) string {
	raw, _ := json.Marshal(v)
	var items []map[string]any
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		if name := asString(item["name"]); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}
func asString(v any) string { s, _ := v.(string); return s }
func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}
