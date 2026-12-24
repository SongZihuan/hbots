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

// Config configures the notification and inbox service.
type Config = service.Config

// WebhookConfig configures one outbound webhook destination.
type WebhookConfig = service.WebhookConfig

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

func (a providerAdapter) Run(ctx context.Context) error {
	return a.svc.Run(ctx)
}

func (a providerAdapter) List(ctx context.Context, userID, role string) (any, error) {
	return a.svc.List(ctx, service.ListQuery{UserID: userID, Role: role})
}

func (a providerAdapter) ListInboxes(ctx context.Context, userID string, roles []string) (any, error) {
	return a.svc.List(ctx, service.ListQuery{UserID: userID, Roles: roles})
}
