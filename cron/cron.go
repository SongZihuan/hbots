package cron

import (
	"context"
	"time"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron/internal/plugin"
	"github.com/SongZihuan/hbots/cron/internal/service"
)

// Service 表示定时任务调度服务。
type Service = service.Service

// Config 配置定时任务调度服务。
type Config = service.Config

// JobSpec 描述单个定时任务规格。
type JobSpec = service.JobSpec

// Runner 执行单次定时任务触发回调。
type Runner = service.Runner

// NewService 构造定时任务调度服务。
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewPlugin 通过 plugin.Provider 接口将 svc 适配为 [contract.Plugin]。
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

// providerAdapter 将 *service.Service 适配为 plugin.Provider。
type providerAdapter struct{ svc *service.Service }

// Run 运行后台定时调度循环。
func (a providerAdapter) Run(ctx context.Context) error { return a.svc.Run(ctx) }

// Status 返回当前全部任务的运行状态快照。
func (a providerAdapter) Status() any { return a.svc.Status() }

// Register 动态注册或更新定时任务。
func (a providerAdapter) Register(name, schedule string, interval time.Duration, immediate bool, payload map[string]any) error {
	return a.svc.Register(service.JobSpec{Name: name, Schedule: schedule, Interval: interval, Immediate: immediate, Payload: payload})
}

// Unregister 停止并删除指定名称的定时任务。
func (a providerAdapter) Unregister(name string) error { return a.svc.Unregister(name) }

// VerifyTriggerToken 校验进程内定时触发令牌。
func (a providerAdapter) VerifyTriggerToken(token string) bool { return a.svc.VerifyTriggerToken(token) }
