package approval

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	clientgw "github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

// DefaultNotifyPipeline 是拉取通知收件箱的默认 query 流水线名称。
const DefaultNotifyPipeline = "notify.pull"

// InboxItem 镜像 notify.pull 返回的单条收件箱通知条目。
type InboxItem struct {
	Seq     int64          `json:"seq"`
	To      string         `json:"to,omitempty"`
	UserID  string         `json:"user_id,omitempty"`
	Role    string         `json:"role,omitempty"`
	Kind    string         `json:"kind,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
	Actions []InboxAction  `json:"actions,omitempty"`
	Read    bool           `json:"read"`
}

// InboxAction 镜像通知条目附带的可执行动作描述。
type InboxAction struct {
	Label    string         `json:"label"`
	Pipeline string         `json:"pipeline"`
	Params   map[string]any `json:"params,omitempty"`
}

// InboxClient 定义按游标拉取未读通知收件箱的客户端接口。
type InboxClient interface {
	PullUnread(ctx context.Context, sinceSeq int64) ([]InboxItem, error)
}

// HTTPInboxClient 基于底层 client/gateway 协议客户端调用 notify.pull。
type HTTPInboxClient struct {
	API                 *clientgw.Client
	Pipeline, To, Token string
}

// NewHTTPInboxClient 使用给定服务端地址、令牌、超时与收件箱选项构造 [*HTTPInboxClient]。
func NewHTTPInboxClient(baseURL, token string, timeout time.Duration, pipeline, to string) *HTTPInboxClient {
	return &HTTPInboxClient{
		API:      clientgw.New(clientgw.Config{BaseURL: baseURL, Token: token, Timeout: timeout}),
		Pipeline: pipeline,
		To:       to,
		Token:    token,
	}
}

// PullUnread 拉取序号大于 sinceSeq 的通知条目。
func (c *HTTPInboxClient) PullUnread(ctx context.Context, sinceSeq int64) ([]InboxItem, error) {
	if c == nil || c.API == nil {
		return nil, fmt.Errorf("缺少服务端 HTTP 客户端")
	}
	inputs := map[string]any{"since_seq": sinceSeq}
	if to := strings.TrimSpace(c.To); to != "" {
		inputs["to"] = to
	}
	resp, err := c.API.Query(ctx, cmp.Or(strings.TrimSpace(c.Pipeline), DefaultNotifyPipeline), inputs)
	if err != nil {
		return nil, errors.New(redactToken(err.Error(), c.Token))
	}
	var res struct {
		Status string `json:"status"`
		Output struct {
			Messages []InboxItem `json:"messages"`
		} `json:"output"`
	}
	if err := resp.Decode(&res); err != nil {
		return nil, fmt.Errorf("解析 notify 收件箱响应失败: %w", err)
	}
	if strings.EqualFold(strings.TrimSpace(res.Status), "failed") {
		return nil, fmt.Errorf("notify 收件箱查询失败（status=%s）", res.Status)
	}
	return res.Output.Messages, nil
}

// redactToken 将错误文案中出现的明文用户令牌替换为脱敏占位符。
func redactToken(s, token string) string {
	if t := strings.TrimSpace(token); t != "" {
		return strings.ReplaceAll(s, t, "<redacted>")
	}
	return s
}
