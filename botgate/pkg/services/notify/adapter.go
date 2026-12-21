package notify

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	AdapterWebhook  = "webhook"
	AdapterLocal    = "local"
	AdapterDingTalk = "dingtalk"
	AdapterFeishu   = "feishu"
	AdapterSlack    = "slack"
)

type Message struct {
	To      string         `json:"to"`
	Kind    string         `json:"kind"`
	Payload map[string]any `json:"payload,omitempty"`
}
type DeliveryRequest struct {
	URL            string
	Adapter        string
	Message        Message
	Headers        map[string]string
	IdempotencyKey string
}
type DeliveryResult struct {
	StatusCode int
	Body       []byte
	Adapter    string
	Signed     bool
	Attempts   int
	Delivered  bool
}
type Adapter interface {
	Name() string
	BuildBody(envelope map[string]any) ([]byte, string, error)
}

func Envelope(msg Message) map[string]any {
	kind := msg.Kind
	if kind == "" {
		kind = "message"
	}
	return map[string]any{"to": msg.To, "kind": kind, "payload": RedactMap(msg.Payload)}
}
func LookupAdapter(name string) (Adapter, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "sse", "cli", AdapterWebhook, "http":
		return webhookAdapter{}, nil
	case AdapterLocal:
		return localAdapter{}, nil
	case AdapterDingTalk, "dingding":
		return textAdapter{AdapterDingTalk, dingTalkWrap}, nil
	case AdapterFeishu, "lark":
		return textAdapter{AdapterFeishu, feishuWrap}, nil
	case AdapterSlack:
		return textAdapter{AdapterSlack, slackWrap}, nil
	default:
		return nil, fmt.Errorf("unknown notify adapter %q", name)
	}
}

type webhookAdapter struct{}

type localAdapter struct{}

func (localAdapter) Name() string { return AdapterLocal }
func (localAdapter) BuildBody(envelope map[string]any) ([]byte, string, error) {
	return webhookAdapter{}.BuildBody(envelope)
}

func (webhookAdapter) Name() string { return AdapterWebhook }
func (webhookAdapter) BuildBody(envelope map[string]any) ([]byte, string, error) {
	raw, err := json.Marshal(RedactMap(envelope))
	return raw, "application/json", err
}

type textAdapter struct {
	name string
	wrap func(string) any
}

func (a textAdapter) Name() string { return a.name }
func (a textAdapter) BuildBody(envelope map[string]any) ([]byte, string, error) {
	safe := RedactMap(envelope)
	raw, err := json.Marshal(safe)
	if err != nil {
		return nil, "", err
	}
	kind, _ := safe["kind"].(string)
	to, _ := safe["to"].(string)
	body, err := json.Marshal(a.wrap(fmt.Sprintf("[botgate:%s -> %s] %s", kind, to, raw)))
	return body, "application/json", err
}
func dingTalkWrap(text string) any {
	return map[string]any{"msgtype": "text", "text": map[string]any{"content": text}}
}
func feishuWrap(text string) any {
	return map[string]any{"msg_type": "text", "content": map[string]any{"text": text}}
}
func slackWrap(text string) any { return map[string]any{"text": text} }
