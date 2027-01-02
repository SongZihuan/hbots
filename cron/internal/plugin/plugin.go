package plugin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/contract"
)

// Provider 运行定时调度循环、返回任务状态快照并管理动态任务。
type Provider interface {
	Run(ctx context.Context) error
	Status() any
	Register(name, schedule string, interval time.Duration, immediate bool, payload map[string]any) error
	Unregister(name string) error
	VerifyTriggerToken(token string) bool
}

// plugin 实现注册后台调度循环与 cron.* 步骤的 [contract.Plugin]。
type plugin struct{ provider Provider }

// New 将 [Provider] 适配为在后台运行调度器的 [contract.Plugin]。
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

// Name 返回插件名称。
func (p *plugin) Name() string { return "cron" }

// Register 向宿主注册后台调度循环与 cron.status、cron.verify、cron.register、cron.unregister 步骤。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("cron provider is required")
	}
	r.AddBackground("cron", contract.AdaptBackground(p.provider.Run))
	for _, typ := range []string{"cron.status", "cron.verify", "cron.register", "cron.unregister"} {
		r.RegisterStep(step{provider: p.provider, typ: typ})
	}
	return nil
}

// step 实现 cron.* 各类调度步骤执行器。
type step struct {
	provider Provider
	typ      string
}

// Type 返回步骤类型名。
func (s step) Type() string { return s.typ }

// Capabilities 声明状态查询与令牌校验为只读、注册与注销为可写，均支持双模式。
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: s.typ == "cron.status" || s.typ == "cron.verify", Modes: contract.StepBoth}
}

// Execute 执行对应的定时任务状态查询、令牌校验、动态注册或注销逻辑。
func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	switch s.typ {
	case "cron.status":
		return map[string]any{"jobs": s.provider.Status()}, nil
	case "cron.verify":
		token := ""
		if spec.Config != nil && spec.Config["token"] != nil {
			var secrets contract.ValueResolver
			if state != nil {
				secrets = state.Secrets
			}
			resolved, err := contract.ResolveSecrets(ctx, spec.Config["token"], secrets)
			if err != nil {
				return nil, err
			}
			token, _ = resolved.(string)
		}
		if token == "" && state != nil && state.Secrets != nil {
			token, _ = state.Secrets.Get(ctx, "runner", "cron_token")
		}
		if !s.provider.VerifyTriggerToken(token) {
			return nil, fmt.Errorf("invalid cron trigger token")
		}
		return map[string]any{"ok": true}, nil
	case "cron.register":
		name, _ := spec.Config["name"].(string)
		schedule, _ := spec.Config["schedule"].(string)
		immediate, _ := spec.Config["immediate"].(bool)
		payload, _ := spec.Config["payload"].(map[string]any)
		var interval time.Duration
		if raw, ok := spec.Config["interval"].(string); ok && strings.TrimSpace(raw) != "" {
			d, err := time.ParseDuration(strings.TrimSpace(raw))
			if err != nil {
				return nil, fmt.Errorf("invalid interval %q: %w", raw, err)
			}
			interval = d
		}
		if err := s.provider.Register(name, schedule, interval, immediate, payload); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "name": strings.TrimSpace(name)}, nil
	case "cron.unregister":
		name, _ := spec.Config["name"].(string)
		if err := s.provider.Unregister(name); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "name": strings.TrimSpace(name)}, nil
	default:
		return nil, fmt.Errorf("unknown cron step %q", s.typ)
	}
}
