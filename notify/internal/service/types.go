package service

import "context"

type RoleResolver func(context.Context, string) ([]string, error)

type Message struct {
	To, Kind string
	Payload  map[string]any
	Actions  any
}

type Item struct {
	Seq     int64          `json:"seq"`
	To      string         `json:"to"`
	UserID  string         `json:"user_id,omitempty"`
	Role    string         `json:"role,omitempty"`
	Kind    string         `json:"kind"`
	Payload map[string]any `json:"payload,omitempty"`
	Actions []Action       `json:"actions,omitempty"`
	Read    bool           `json:"read"`

	lead bool // first row of one Send; carries persistent-webhook delivery
}

type ListQuery struct {
	UserID, Role string
	Roles        []string
	SinceSeq     int64
}

type WebhookFailure struct{ URL, To, Kind, Error string }
