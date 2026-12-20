package notify

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ParseCallback verifies an inbound notify callback and returns a redacted Message.
func ParseCallback(secret string, body []byte, timestamp, signature string, now time.Time, maxSkew time.Duration) (Message, error) {
	if !VerifyRequest(secret, body, timestamp, signature, now, maxSkew) {
		return Message{}, fmt.Errorf("invalid notify callback signature")
	}
	var raw struct {
		To      string         `json:"to"`
		Kind    string         `json:"kind"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Message{}, fmt.Errorf("decode notify callback: %w", err)
	}
	if strings.TrimSpace(raw.To) == "" {
		return Message{}, fmt.Errorf("notify callback requires 'to'")
	}
	if raw.Kind == "" {
		raw.Kind = "message"
	}
	return Message{To: raw.To, Kind: raw.Kind, Payload: RedactMap(raw.Payload)}, nil
}
