package botgate

import (
	"context"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	"github.com/SongZihuan/hbots/contract"
)

type contractPlugin struct{ inner contract.Plugin }

func adaptContractPlugin(p contract.Plugin) plugin.Plugin {
	return contractPlugin{inner: p}
}

func (p contractPlugin) Name() string { return p.inner.Name() }

func (p contractPlugin) Register(r plugin.Registrar) error {
	return p.inner.Register(contractRegistrar{inner: r})
}

type contractRegistrar struct{ inner plugin.Registrar }

func (r contractRegistrar) Host() contract.Host { return r.inner.Host() }

func (r contractRegistrar) RegisterStep(exec contract.StepExecutor) {
	r.inner.RegisterStep(contractStep{inner: exec})
}

func (r contractRegistrar) RegisterVarProvider(namespace string, p contract.ValueProvider) {
	r.inner.RegisterVarProvider(namespace, p)
}

func (r contractRegistrar) RegisterSecretProvider(namespace string, p contract.ValueProvider) {
	r.inner.RegisterSecretProvider(namespace, p)
}

func (r contractRegistrar) AddBackground(name string, fn func(ctx context.Context, host contract.Host) error) {
	if fn == nil {
		return
	}
	r.inner.AddBackground(name, func(ctx context.Context, host plugin.Host) error {
		return fn(ctx, host)
	})
}

type contractStep struct{ inner contract.StepExecutor }

func (s contractStep) Type() string { return s.inner.Type() }

func (s contractStep) Capabilities() plugin.StepCapabilities {
	return contract.CapabilitiesOf(s.inner)
}

func (s contractStep) BoundNamespaces() []string {
	if binder, ok := s.inner.(contract.StepNamespaceBinder); ok {
		return binder.BoundNamespaces()
	}
	return nil
}

func (s contractStep) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	return s.inner.Execute(ctx, contract.StepSpec{ID: step.ID, Type: step.Type, Config: step.Config}, contractState(state))
}

func contractState(state *plugin.StepState) *contract.StepState {
	if state == nil {
		return nil
	}
	out := &contract.StepState{
		Inputs:       state.Inputs,
		StepOut:      state.StepOut,
		Vars:         state.Vars,
		Secrets:      state.Secrets,
		SetRunVar:    state.SetRunVar,
		SetRunSecret: state.SetRunSecret,
	}
	if state.Run != nil {
		out.Run = &contract.RunMeta{
			ID:           state.Run.ID,
			PipelineName: state.Run.PipelineName,
			ActorID:      state.Run.ActorID,
			Inputs:       state.Run.Inputs,
		}
	}
	return out
}
