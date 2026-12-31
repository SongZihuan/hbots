// Package notify provides the entry facade for the notification and inbox
// service and its decoupled BotGate plugin adapter.
package notify

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/notify/internal/plugin"
	"github.com/SongZihuan/hbots/notify/internal/service"
)

// Service is the notification and inbox service.
type Service = service.Service

// ListQuery filters inbox list queries.
type ListQuery = service.ListQuery

// Action is a generic executable button stored with a notification message.
type Action = service.Action

// Config configures the notification and inbox service.
type Config = service.Config

// WebhookConfig configures one outbound webhook destination.
type WebhookConfig = service.WebhookConfig

// WebhookInput creates or updates a persistent webhook.
type WebhookInput = service.WebhookInput

// WebhookInfo is the redacted view of a persistent webhook.
type WebhookInfo = service.WebhookInfo

// ErrWebhookNotFound is returned when a webhook id does not exist.
var ErrWebhookNotFound = service.ErrWebhookNotFound

// ErrWebhookKeyRequired is returned when saving a signing secret or headers without an encryption key.
var ErrWebhookKeyRequired = service.ErrWebhookKeyRequired

// ValidateWebhookTarget validates and normalizes a webhook target.
func ValidateWebhookTarget(target string) (string, error) { return service.ValidateTarget(target) }

// NewService opens the notification and inbox service.
func NewService(cfg Config) (*Service, error) {
	return service.Open(cfg)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

func (a providerAdapter) Notify(ctx context.Context, to, kind string, payload map[string]any) error {
	return a.svc.Notify(ctx, to, kind, payload)
}

func (a providerAdapter) Send(ctx context.Context, to, kind string, payload map[string]any, actions any) error {
	return a.svc.Send(ctx, service.Message{To: to, Kind: kind, Payload: payload, Actions: actions})
}

func (a providerAdapter) Run(ctx context.Context) error {
	return a.svc.Run(ctx)
}

func (a providerAdapter) List(ctx context.Context, userID, role string) (any, error) {
	q := service.ListQuery{UserID: userID, Role: role}
	if role != "" {
		q.Roles = []string{role}
	}
	return a.svc.List(ctx, q)
}

func (a providerAdapter) ListInboxes(ctx context.Context, userID string, roles []string) (any, error) {
	return a.svc.List(ctx, service.ListQuery{UserID: userID, Roles: roles})
}
