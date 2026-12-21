// Package gateway is the human-side BotGate HTTP client. It never opens server databases.
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/hbots/internal/clientcfg"
)

type Ticket struct {
	MessageID, FlowID, Repo, Title, HTMLURL, LockedHeadSHA, MergeMethod, Status, ChecksSummary string
	PRNumber, ChangedFiles, Additions, Deletions                                               int
}
type Flow struct {
	FlowID, Status, Reason, HeadSHA, MergeMethod, Repo string
	PRNumber                                           int
}
type Client struct {
	api   *httpapi.Client
	token string
	url   string
}

func New(gatewayURL, token string) *Client {
	return &Client{api: httpapi.New(httpapi.Config{BaseURL: gatewayURL, Token: token}), token: token, url: gatewayURL}
}
func (c *Client) GatewayURL() string { return c.url }

func Open(configPath, gatewayURL string) (*Client, error) {
	path, err := clientcfg.ResolvePath(configPath)
	if err != nil {
		return nil, err
	}
	cfg, err := clientcfg.Load(path)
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
	out, err := c.exec(ctx, false, "notify.pull", map[string]any{"limit": 50})
	if err != nil {
		return nil, err
	}
	var kept []Ticket
	for _, ticket := range parseTickets(out) {
		if flow, err := c.GetFlow(ctx, ticket.FlowID); err == nil && flow.Status != "" {
			ticket.Status = flow.Status
		} else if ticket.Status == "" {
			ticket.Status = "pending"
		}
		if ticket.Status == "pending" {
			kept = append(kept, ticket)
		}
	}
	return kept, nil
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
	return Flow{FlowID: asString(out["flow_id"]), Status: asString(out["status"]), Reason: asString(out["reason"]), HeadSHA: asString(out["head_sha"]), MergeMethod: asString(out["merge_method"]), Repo: asString(out["repo"]), PRNumber: asInt(out["pr_number"])}, nil
}

func (c *Client) exec(ctx context.Context, command bool, pipeline string, inputs map[string]any) (map[string]any, error) {
	var resp *httpapi.Response
	var err error
	if command {
		resp, err = c.api.Command(ctx, pipeline, inputs)
	} else {
		resp, err = c.api.Query(ctx, pipeline, inputs)
	}
	if err != nil {
		return nil, err
	}
	var res gate.ExecuteResult
	if err := resp.Decode(&res); err != nil {
		return nil, err
	}
	if res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

func parseTickets(out map[string]any) []Ticket {
	raw, _ := json.Marshal(out["messages"])
	var msgs []struct {
		ID, Kind string
		Payload  map[string]any
	}
	_ = json.Unmarshal(raw, &msgs)
	seen := map[string]bool{}
	var tickets []Ticket
	for _, msg := range msgs {
		p := msg.Payload
		t := Ticket{MessageID: msg.ID, FlowID: asString(p["flow_id"]), Repo: asString(p["repo"]), Title: asString(p["title"]), HTMLURL: asString(p["html_url"]), LockedHeadSHA: asString(p["locked_head_sha"]), MergeMethod: asString(p["merge_method"]), ChecksSummary: formatChecks(p["checks_summary"]), PRNumber: asInt(p["pr_number"]), ChangedFiles: asInt(p["changed_files"]), Additions: asInt(p["additions"]), Deletions: asInt(p["deletions"])}
		if msg.Kind != "pr_release_approval" || t.FlowID == "" || seen[t.FlowID] {
			continue
		}
		seen[t.FlowID] = true
		tickets = append(tickets, t)
	}
	return tickets
}

func formatChecks(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if m, ok := v.(map[string]any); ok {
		if s := asString(m["verdict"]); s != "" {
			return s
		}
	}
	return ""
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
