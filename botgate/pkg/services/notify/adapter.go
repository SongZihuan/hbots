package notify

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	AdapterWebhook  = "webhook"
	AdapterDingTalk = "dingtalk"
	AdapterFeishu   = "feishu"
	AdapterSlack    = "slack"
)

// Adapter converts a canonical notify envelope into a platform-specific webhook body.
// Interactive IM approval cards are out of scope; adapters only need to deliver
// structured parameters and an action entry.
type Adapter interface {
	Name() string
	BuildBody(envelope map[string]any) ([]byte, string, error)
}

type webhookAdapter struct{}

func (webhookAdapter) Name() string { return AdapterWebhook }

func (webhookAdapter) BuildBody(envelope map[string]any) ([]byte, string, error) {
	raw, err := json.Marshal(envelope)
	return raw, "application/json", err
}

type textAdapter struct {
	name   string
	wrapFn func(text string) any
}

func (a textAdapter) Name() string { return a.name }

func (a textAdapter) BuildBody(envelope map[string]any) ([]byte, string, error) {
	text, err := renderText(envelope)
	if err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(a.wrapFn(text))
	return raw, "application/json", err
}

func defaultAdapters() map[string]Adapter {
	return map[string]Adapter{
		AdapterWebhook: webhookAdapter{},
		AdapterDingTalk: textAdapter{
			name: AdapterDingTalk,
			wrapFn: func(text string) any {
				return map[string]any{
					"msgtype": "text",
					"text":    map[string]any{"content": text},
				}
			},
		},
		AdapterFeishu: textAdapter{
			name: AdapterFeishu,
			wrapFn: func(text string) any {
				return map[string]any{
					"msg_type": "text",
					"content":  map[string]any{"text": text},
				}
			},
		},
		AdapterSlack: textAdapter{
			name: AdapterSlack,
			wrapFn: func(text string) any {
				return map[string]any{"text": text}
			},
		},
	}
}

func renderText(envelope map[string]any) (string, error) {
	raw, err := json.Marshal(envelope)
	if err != nil {
		return "", err
	}
	kind, _ := envelope["kind"].(string)
	to, _ := envelope["to"].(string)
	return fmt.Sprintf("[botgate:%s -> %s] %s", kind, to, string(raw)), nil
}

func normalizeAdapterName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "sse", "cli", AdapterWebhook, "http":
		return AdapterWebhook
	case AdapterDingTalk, "dingding":
		return AdapterDingTalk
	case AdapterFeishu, "lark":
		return AdapterFeishu
	case AdapterSlack:
		return AdapterSlack
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}
