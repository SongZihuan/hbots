package secret

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

type plugin struct {
	svc *Service
	ns  string
}

// NewPlugin adapts Service as a contract.Plugin that registers a SecretProvider.
func NewPlugin(svc *Service, namespace string) contract.Plugin {
	if namespace = strings.TrimSpace(namespace); namespace == "" {
		namespace = "secret"
	}
	return &plugin{svc: svc, ns: namespace}
}

func (p *plugin) Name() string { return "secret" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.svc == nil {
		return fmt.Errorf("secret service is required")
	}
	r.RegisterSecretProvider(p.ns, p.svc.Resolver())
	return nil
}
