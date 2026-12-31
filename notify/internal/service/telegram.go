package service

import (
	"encoding/json"
	"fmt"
	"strings"
)

func normalizeWebhookFormat(format string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "json":
		return "", nil
	case "telegram":
		return "telegram", nil
	default:
		return "", fmt.Errorf("format must be empty or telegram")
	}
}

func parseTelegramKeyboard(raw json.RawMessage) ([][]map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var rows [][]map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("telegram_keyboard must be a JSON array of button rows")
	}
	for _, row := range rows {
		if len(row) == 0 {
			return nil, fmt.Errorf("telegram_keyboard must be a JSON array of button rows")
		}
		for _, btn := range row {
			text, _ := btn["text"].(string)
			if strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("telegram_keyboard buttons require text")
			}
		}
	}
	return rows, nil
}

func webhookBody(hook WebhookConfig, item Item) ([]byte, error) {
	if hook.Format != "telegram" {
		return json.Marshal(item)
	}
	if strings.TrimSpace(hook.TelegramChatID) == "" {
		return nil, fmt.Errorf("telegram_chat_id is required when format is telegram")
	}
	body := map[string]any{"chat_id": hook.TelegramChatID, "text": telegramText(item)}
	if kb := telegramKeyboard(hook, item); kb != nil {
		body["reply_markup"] = map[string]any{"inline_keyboard": kb}
	}
	return json.Marshal(body)
}

func telegramText(item Item) string {
	text := item.Kind
	if item.Payload != nil {
		if v, ok := item.Payload["text"].(string); ok && strings.TrimSpace(v) != "" {
			text = v
		} else if raw, _ := json.Marshal(item.Payload); len(raw) > 0 && string(raw) != "null" && item.Kind != "webhook.test" {
			text = item.Kind + " " + string(raw)
		}
	}
	r := []rune(strings.TrimSpace(text))
	if len(r) == 0 {
		return "(empty)"
	}
	if len(r) > 4096 {
		return string(r[:4096])
	}
	return string(r)
}

func telegramKeyboard(hook WebhookConfig, item Item) any {
	if item.Payload != nil {
		if kb, ok := item.Payload["inline_keyboard"]; ok && kb != nil {
			return kb
		}
	}
	if len(hook.TelegramKeyboard) > 0 {
		return hook.TelegramKeyboard
	}
	return nil
}
