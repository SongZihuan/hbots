// Package cron provides the entry facade for the in-process cron scheduler
// service and its decoupled BotGate plugin adapter.
package cron

import (
	"context"
	"time"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron/internal/plugin"
	"github.com/SongZihuan/hbots/cron/internal/service"
)

// Service is the cron scheduler service.
type Service = service.Service

// Config configures the cron scheduler service.
type Config = service.Config

// JobSpec describes a scheduled job.
type JobSpec = service.JobSpec

// Runner executes one job trigger.
type Runner = service.Runner

// NewService constructs the cron scheduler service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

func (a providerAdapter) Run(ctx context.Context) error { return a.svc.Run(ctx) }
func (a providerAdapter) Status() any                   { return a.svc.Status() }
func (a providerAdapter) Register(name, schedule string, interval time.Duration, immediate bool, payload map[string]any) error {
	return a.svc.Register(service.JobSpec{Name: name, Schedule: schedule, Interval: interval, Immediate: immediate, Payload: payload})
}
func (a providerAdapter) Unregister(name string) error { return a.svc.Unregister(name) }
func (a providerAdapter) Invoke(ctx context.Context, pipeline string, inputs map[string]any) error {
	return a.svc.Invoke(ctx, pipeline, inputs)
}
func (a providerAdapter) VerifyTriggerToken(token string) bool {
	return a.svc.VerifyTriggerToken(token)
}
