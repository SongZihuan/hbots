package demo

import (
	"context"
	"strings"

	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
	webhooksvc "github.com/SongZihuan/hbots/botgate/pkg/services/webhook"
)

// Client wraps the protocol-level pkg/client/httpapi.Client with demo pipeline sugar
// (auth.me, inbox.list, work.list, work.reply) as well as peripheral gateway clients
// (channel SSE stream and webhook ingress).
type Client struct {
	*httpapi.Client
	token      string
	gatewayURL string
}

// NewClient constructs a demo Client backed by pkg/client/httpapi and an optional peripheral gatewayURL.
func NewClient(cfg httpapi.Config, gatewayURL ...string) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultServerURL
	}
	gw := DefaultGatewayURL
	if len(gatewayURL) > 0 && strings.TrimSpace(gatewayURL[0]) != "" {
		gw = strings.TrimRight(strings.TrimSpace(gatewayURL[0]), "/")
	}
	return &Client{
		Client:     httpapi.New(cfg),
		token:      cfg.Token,
		gatewayURL: gw,
	}
}

// Me queries the current identity via the demo `auth.me` pipeline.
func (c *Client) Me(ctx context.Context) (*httpapi.Response, error) {
	return c.Query(ctx, "auth.me", nil)
}

// Inbox queries inbox messages via the demo `inbox.list` pipeline.
func (c *Client) Inbox(ctx context.Context) (*httpapi.Response, error) {
	return c.Query(ctx, "inbox.list", nil)
}

// WatchInbox subscribes to live SSE events from the demo peripheral channel service (/channel/sse).
func (c *Client) WatchInbox(ctx context.Context, onEvent func(channelsvc.SSEEvent) error) error {
	chClient := channelsvc.NewClient(c.gatewayURL+"/channel", nil)
	return chClient.Watch(ctx, c.token, onEvent)
}

// EmitEvent sends a webhook event to the demo peripheral webhook gateway (/webhook/<event>).
func (c *Client) EmitEvent(ctx context.Context, eventName, matchKey string, payload map[string]any) (*httpapi.Response, error) {
	whClient := webhooksvc.NewClient(c.gatewayURL+"/webhook", nil).WithSecret(DemoWebhookSecret)
	return whClient.Emit(ctx, eventName, matchKey, payload)
}

// Works lists work items via the demo `work.list` pipeline.
func (c *Client) Works(ctx context.Context, all bool) (*httpapi.Response, error) {
	return c.Query(ctx, "work.list", map[string]any{"all": all})
}

// Reply submits a structured reply to a work item via the demo `work.reply` pipeline.
func (c *Client) Reply(ctx context.Context, workID string, fields map[string]any) (*httpapi.Response, error) {
	return c.Command(ctx, "work.reply", map[string]any{
		"work_id": workID,
		"reply":   fields,
	})
}

// Approve approves a work item via the demo `work.reply` pipeline.
func (c *Client) Approve(ctx context.Context, workID, comment string) (*httpapi.Response, error) {
	return c.Reply(ctx, workID, map[string]any{
		"decision": "approve",
		"comment":  comment,
	})
}

// Reject rejects a work item via the demo `work.reply` pipeline.
func (c *Client) Reject(ctx context.Context, workID, comment string) (*httpapi.Response, error) {
	return c.Reply(ctx, workID, map[string]any{
		"decision": "reject",
		"comment":  comment,
	})
}
