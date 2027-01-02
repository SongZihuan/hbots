package ticket

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/ticket/internal/plugin"
	"github.com/SongZihuan/hbots/ticket/internal/service"
)

// Service 表示审批工单服务。
type Service = service.Service

// Config 配置审批工单服务。
type Config = service.Config

// EventSink 发布标准工单生命周期事件。
type EventSink = service.EventSink

// NewService 打开审批工单服务。
func NewService(cfg Config, events EventSink) (*Service, error) {
	return service.Open(cfg, events)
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

// Create 创建待审批工单并返回插件记录视图。
func (a providerAdapter) Create(approverRole, summary string, snapshot map[string]any) (*plugin.Record, error) {
	item, err := a.svc.Create(approverRole, summary, snapshot)
	return toRecord(item), err
}

// Get 按 ID 查询审批工单并返回插件记录视图。
func (a providerAdapter) Get(id string) (*plugin.Record, error) {
	item, err := a.svc.Get(id)
	return toRecord(item), err
}

// List 按状态和审批角色筛选工单列表。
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

// Approve 批准指定工单并返回更新后的插件记录视图。
func (a providerAdapter) Approve(ctx context.Context, id, actorID string, actorRoles []string, note string) (*plugin.Record, error) {
	item, err := a.svc.Approve(ctx, id, actorID, actorRoles, note)
	return toRecord(item), err
}

// Reject 驳回指定工单并返回更新后的插件记录视图。
func (a providerAdapter) Reject(ctx context.Context, id, actorID string, actorRoles []string, note string) (*plugin.Record, error) {
	item, err := a.svc.Reject(ctx, id, actorID, actorRoles, note)
	return toRecord(item), err
}

// toRecord 将服务层工单转换为插件层记录投影。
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
