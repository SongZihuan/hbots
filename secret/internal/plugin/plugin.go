package plugin

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Provider 在单个命名空间内按键名解析密钥值。
type Provider = contract.ValueProvider

// plugin 实现注册 SecretProvider 的 [contract.Plugin]。
type plugin struct {
	provider Provider
	ns       string
}

// New 将 [Provider] 适配为向指定命名空间注册 SecretProvider 的 [contract.Plugin]。
func New(p Provider, namespace string) contract.Plugin {
	if namespace = strings.TrimSpace(namespace); namespace == "" {
		namespace = "secret"
	}
	return &plugin{provider: p, ns: namespace}
}

// Name 返回插件名称。
func (p *plugin) Name() string { return "secret" }

// Register 向宿主注册命名空间对应的密钥提供者。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("secret provider is required")
	}
	r.RegisterSecretProvider(p.ns, p.provider)
	return nil
}
