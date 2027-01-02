package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Provider 提供通知投递、后台 Webhook 调度与收件箱读取能力。
type Provider interface {
	contract.Notifier
	Send(ctx context.Context, to, kind string, payload map[string]any, actions any) error
	Run(ctx context.Context) error
	List(ctx context.Context, userID, role string) (any, error)
	ListInboxes(ctx context.Context, userID string, roles []string) (any, error)
}

// plugin 实现注册 notify.send、notify.pull 与后台投递循环的 [contract.Plugin]。
type plugin struct{ provider Provider }

// New 将 [Provider] 适配为通知投递与收件箱查询插件。
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

// Name 返回插件名称。
func (p *plugin) Name() string { return "notify" }

// Notifier 返回底层的进程内通知投递契约实现。
func (p *plugin) Notifier() contract.Notifier {
	if p.provider == nil {
		return nil
	}
	return p.provider
}

// Register 向宿主注册 notify.send、notify.pull 步骤以及后台 Webhook 投递循环。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("notify provider is required")
	}
	r.RegisterStep(step{provider: p.provider, typ: "notify.send"})
	r.RegisterStep(step{provider: p.provider, typ: "notify.pull"})
	r.AddBackground("notify", contract.AdaptBackground(p.provider.Run))
	return nil
}

// step 实现 notify.send 与 notify.pull 步骤执行器。
type step struct {
	provider Provider
	typ      string
}

// Type 返回步骤类型名。
func (s step) Type() string { return s.typ }

// Capabilities 声明 notify.pull 只读、notify.send 可写且均支持双模式。
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: s.typ != "notify.send", Modes: contract.StepBoth}
}

// Execute 执行通知发送或经身份校验后的收件箱拉取。
func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	to := cfg(spec, state, "to")
	if s.typ == "notify.send" {
		kind := cfg(spec, state, "kind")
		if kind == "" {
			kind = "notice"
		}
		payload, _ := first(spec, state, "payload").(map[string]any)
		if err := s.provider.Send(ctx, to, kind, payload, first(spec, state, "actions")); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "to": to, "kind": kind}, nil
	}
	actor, roles := verifiedActor(ctx, state)
	if actor == "" {
		return nil, fmt.Errorf("authenticated actor is required")
	}
	if to == "" {
		items, err := s.provider.ListInboxes(ctx, actor, roles)
		if err != nil {
			return nil, err
		}
		return map[string]any{"messages": items}, nil
	}
	userID, role := actor, ""
	if r, ok := strings.CutPrefix(to, "role:"); ok {
		if !contains(roles, r) {
			return nil, fmt.Errorf("actor %q cannot pull role inbox %q", actor, r)
		}
		userID, role = actor, r
	} else if id := strings.TrimPrefix(to, "user:"); id != actor {
		return nil, fmt.Errorf("actor %q cannot pull inbox %q", actor, to)
	}
	items, err := s.provider.List(ctx, userID, role)
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": items}, nil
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
		actor = state.Run.ActorID
	}
	var roles []string
	if state.Vars != nil {
		if raw, err := state.Vars.Get(ctx, "runner", "actor_roles"); err == nil {
			roles = decodeRoles(raw)
		}
	}
	return strings.TrimSpace(actor), roles
}

// decodeRoles 解码并去重角色 JSON 数组。
func decodeRoles(raw string) []string {
	var roles []string
	if json.Unmarshal([]byte(raw), &roles) != nil {
		return nil
	}
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		if _, ok := seen[role]; ok {
			continue
		}
		seen[role] = struct{}{}
		out = append(out, role)
	}
	return out
}

// contains 报告切片中是否包含去除首尾空白后的目标字符串。
func contains(items []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// cfg 从步骤配置或输入参数中读取并裁剪字符串字段。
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
