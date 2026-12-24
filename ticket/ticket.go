// Package ticket provides the entry facade for the approval ticket service
// and its decoupled BotGate plugin adapter.
package ticket

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/ticket/internal/plugin"
	"github.com/SongZihuan/hbots/ticket/internal/service"
)

// Service is the approval ticket service.
type Service = service.Service

// Config configures the approval ticket service.
type Config = service.Config

// EventSink publishes standard ticket lifecycle events.
type EventSink = service.EventSink

// NewService opens the approval ticket service.
func NewService(cfg Config, events EventSink) (*Service, error) {
	return service.Open(cfg, events)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

func (a providerAdapter) Create(approverRole, summary string, snapshot map[string]any) (*plugin.Record, error) {
	item, err := a.svc.Create(approverRole, summary, snapshot)
	return toRecord(item), err
}

func (a providerAdapter) Get(id string) (*plugin.Record, error) {
	item, err := a.svc.Get(id)
	return toRecord(item), err
}

func (a providerAdapter) List(status, approverRole string) ([]plugin.Record, error) {
	items, err := a.svc.List(status, approverRole)
	if err != nil {
		return nil, err
	}
	out := make([]plugin.Record, len(items))
	for i := range items {
		out[i] = *toRecord(&items[i])
	}
	return out, nil
}

func (a providerAdapter) Approve(ctx context.Context, id, actorID string, actorRoles []string, note string) (*plugin.Record, error) {
	item, err := a.svc.Approve(ctx, id, actorID, actorRoles, note)
	return toRecord(item), err
}

func (a providerAdapter) Reject(ctx context.Context, id, actorID string, actorRoles []string, note string) (*plugin.Record, error) {
	item, err := a.svc.Reject(ctx, id, actorID, actorRoles, note)
	return toRecord(item), err
}

func toRecord(item *service.Ticket) *plugin.Record {
	if item == nil {
		return nil
	}
	return &plugin.Record{
		ID:           item.ID,
		Status:       item.Status,
		ApproverRole: item.ApproverRole,
		Summary:      item.Summary,
		DecidedBy:    item.DecidedBy,
		DecisionNote: item.DecisionNote,
		Snapshot:     item.Snapshot,
	}
}
