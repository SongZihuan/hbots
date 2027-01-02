package plugin

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/contract"
)

// Provider 返回已配置的回调端点名称。
type Provider interface {
	Status() any
}

// plugin 实现注册 hook.status 步骤的 [contract.Plugin]。
type plugin struct{ provider Provider }

// New 将 [Provider] 适配为 [contract.Plugin]。
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

// Name 返回插件名称。
func (p *plugin) Name() string { return "hook" }

// Register 向宿主注册 hook.status 只读步骤。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("hook provider is required")
	}
	r.RegisterStep(step{provider: p.provider})
	return nil
}

// step 实现 hook.status 只读步骤执行器。
type step struct{ provider Provider }

// Type 返回步骤类型名。
func (s step) Type() string { return "hook.status" }

// Capabilities 声明 hook.status 为只读且支持双模式的步骤。
func (s step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

// Execute 返回已配置的全部入站回调端点列表。
func (s step) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return map[string]any{"endpoints": s.provider.Status()}, nil
}
