package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Record 表示插件侧持有的审批工单投影视图。
type Record struct {
	ID           string
	Status       string
	ApproverRole string
	Summary      string
	DecidedBy    string
	DecisionNote string
	Snapshot     map[string]any
}

// Provider 管理审批工单的完整生命周期操作。
type Provider interface {
	Create(approverRole, summary string, snapshot map[string]any) (*Record, error)
	Get(id string) (*Record, error)
	List(status, approverRole string) ([]Record, error)
	Approve(ctx context.Context, id, actorID string, actorRoles []string, note string) (*Record, error)
	Reject(ctx context.Context, id, actorID string, actorRoles []string, note string) (*Record, error)
}

// plugin 实现注册 ticket.* 步骤的 [contract.Plugin]。
type plugin struct{ provider Provider }

// New 将 [Provider] 适配为暴露审批工单状态机的 [contract.Plugin]。
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

// Name 返回插件名称。
func (p *plugin) Name() string { return "ticket" }

// Register 向宿主注册 ticket.create、ticket.get、ticket.list、ticket.approve 与 ticket.reject 步骤。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("ticket provider is required")
	}
	for _, typ := range []string{"ticket.create", "ticket.get", "ticket.list", "ticket.approve", "ticket.reject"} {
		r.RegisterStep(step{provider: p.provider, typ: typ})
	}
	return nil
}

// step 实现 ticket.* 各类审批工单步骤执行器。
type step struct {
	provider Provider
	typ      string
}

// Type 返回步骤类型名。
func (s step) Type() string { return s.typ }

// Capabilities 声明查询类步骤为只读、变更类步骤为可写，均支持双模式。
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: s.typ == "ticket.get" || s.typ == "ticket.list", Modes: contract.StepBoth}
}

// Execute 执行对应的工单创建、查询、列表或审批决策操作。
func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	switch s.typ {
	case "ticket.create":
		snap, _ := first(spec, state, "snapshot").(map[string]any)
		item, err := s.provider.Create(cfg(spec, state, "approver_role"), cfg(spec, state, "summary"), snap)
		return recordOut(item), err
	case "ticket.get":
		item, err := s.provider.Get(cfg(spec, state, "id"))
		return recordOut(item), err
	case "ticket.list":
		items, err := s.provider.List(cfg(spec, state, "status"), cfg(spec, state, "approver_role"))
		out := make([]map[string]any, 0, len(items))
		for i := range items {
			out = append(out, recordOut(&items[i]))
		}
		return map[string]any{"tickets": out}, err
	default:
		actor, roles := verifiedActor(ctx, state)
		if actor == "" {
			return nil, fmt.Errorf("authenticated actor is required")
		}
		id, note := cfg(spec, state, "id"), cfg(spec, state, "note")
		var item *Record
		var err error
		if s.typ == "ticket.approve" {
			item, err = s.provider.Approve(ctx, id, actor, roles, note)
		} else {
			item, err = s.provider.Reject(ctx, id, actor, roles, note)
		}
		return recordOut(item), err
	}
}

// recordOut 将工单记录投影转换为步骤输出映射。
func recordOut(item *Record) map[string]any {
	if item == nil {
		return nil
	}
	return map[string]any{"id": item.ID, "status": item.Status, "approver_role": item.ApproverRole, "summary": item.Summary, "snapshot": item.Snapshot, "decided_by": item.DecidedBy, "decision_note": item.DecisionNote}
}

// verifiedActor 从运行变量或运行元数据中提取已验明的执行者 ID 与角色列表。
func verifiedActor(ctx context.Context, state *contract.StepState) (string, []string) {
	if state == nil {
		return "", nil
	}
	actor := ""
	if state.Vars != nil {
		actor, _ = state.Vars.Get(ctx, "runner", "actor_id")
	}
	if actor == "" && state.Run != nil {
		actor = strings.TrimSpace(state.Run.ActorID)
	}
	roles := []string{}
	if state.Vars != nil {
		if raw, err := state.Vars.Get(ctx, "runner", "actor_roles"); err == nil {
			roles = decodeRoles(raw)
		}
	}
	return strings.TrimSpace(actor), roles
}

// decodeRoles 解码角色 JSON 数组。
func decodeRoles(raw string) []string {
	var roles []string
	if json.Unmarshal([]byte(raw), &roles) != nil {
		return nil
	}
	return roles
}

// cfg 从步骤配置或输入参数读取并裁剪字符串字段。
func cfg(spec contract.StepSpec, state *contract.StepState, key string) string {
	v, _ := first(spec, state, key).(string)
	return strings.TrimSpace(v)
}

// first 优先从步骤配置取值，缺失时回退到流水线输入参数。
func first(spec contract.StepSpec, state *contract.StepState, key string) any {
	if spec.Config != nil {
		if v, ok := spec.Config[key]; ok && v != nil {
			return v
		}
	}
	if state != nil {
		return state.Inputs[key]
	}
	return nil
}
