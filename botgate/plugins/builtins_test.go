package plugins

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

type stubPlugin struct{ name string }

func (s stubPlugin) Name() string                    { return s.name }
func (s stubPlugin) Register(plugin.Registrar) error { return nil }

type stubNotifier struct{}

func (stubNotifier) Notify(context.Context, string, string, map[string]any) error { return nil }

type notifyProviderPlugin struct{ stubPlugin }

func (p notifyProviderPlugin) Notifier() plugin.Notifier { return stubNotifier{} }

type notifyConsumerPlugin struct {
	stubPlugin
	got plugin.Notifier
}

func (p *notifyConsumerPlugin) SetNotifier(n plugin.Notifier) { p.got = n }

func TestAssembleWiresProviderToConsumer(t *testing.T) {
	provider := notifyProviderPlugin{stubPlugin: stubPlugin{name: "notify"}}
	consumer := &notifyConsumerPlugin{stubPlugin: stubPlugin{name: "githubflow"}}
	Assemble([]plugin.Plugin{provider, consumer})
	if consumer.got == nil {
		t.Fatal("expected catalog Assemble to inject the shared notifier")
	}
}

func TestAssembleNoopsWithoutProvider(t *testing.T) {
	consumer := &notifyConsumerPlugin{stubPlugin: stubPlugin{name: "githubflow"}}
	Assemble([]plugin.Plugin{consumer})
	if consumer.got != nil {
		t.Fatal("expected consumer notifier to stay unset when no provider is loaded")
	}
}
