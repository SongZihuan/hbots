package pluginhost

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

type stubPlugin struct {
	name string
	cfg  map[string]any
}

func (s *stubPlugin) Name() string                    { return s.name }
func (s *stubPlugin) Register(plugin.Registrar) error { return nil }

func boolPtr(v bool) *bool { return &v }

func TestRegistryLoadOnDemandAndOptIn(t *testing.T) {
	reg := NewRegistry()
	reg.Register("auth", true, func(raw map[string]any) (plugin.Plugin, error) {
		return &stubPlugin{name: "auth", cfg: raw}, nil
	})
	reg.Register("cron", true, func(raw map[string]any) (plugin.Plugin, error) {
		return &stubPlugin{name: "cron", cfg: raw}, nil
	})
	reg.Register("1password", false, func(raw map[string]any) (plugin.Plugin, error) {
		return &stubPlugin{name: "1password", cfg: raw}, nil
	})

	// Default load: auth & cron enabled, 1password opt-in (disabled by default).
	plugins, err := reg.Load(nil)
	if err != nil {
		t.Fatalf("default Load failed: %v", err)
	}
	if len(plugins) != 2 || plugins[0].Name() != "auth" || plugins[1].Name() != "cron" {
		t.Fatalf("unexpected default plugins: %#v", plugins)
	}

	// Disable cron, enable 1password with config payload.
	plugins, err = reg.Load(map[string]Spec{
		"cron":      {Enabled: boolPtr(false)},
		"1password": {Enabled: boolPtr(true), Config: map[string]any{"vault": "prod"}},
	})
	if err != nil {
		t.Fatalf("configured Load failed: %v", err)
	}
	if len(plugins) != 2 || plugins[0].Name() != "auth" || plugins[1].Name() != "1password" {
		t.Fatalf("unexpected configured plugins: %#v", plugins)
	}
	op := plugins[1].(*stubPlugin)
	if op.cfg["vault"] != "prod" {
		t.Fatalf("expected vault=prod payload, got %#v", op.cfg)
	}
}

func TestRegistryRejectsUnknownPlugin(t *testing.T) {
	reg := NewRegistry()
	reg.Register("auth", true, func(raw map[string]any) (plugin.Plugin, error) {
		return &stubPlugin{name: "auth"}, nil
	})

	_, err := reg.Load(map[string]Spec{
		"typo_plugin": {Enabled: boolPtr(true)},
	})
	if err == nil || !strings.Contains(err.Error(), "typo_plugin") {
		t.Fatalf("expected unknown plugin error, got %v", err)
	}
}

type stubNotifier struct{}

func (stubNotifier) Notify(context.Context, string, string, map[string]any) error { return nil }

type notifyProviderPlugin struct{ stubPlugin }

func (p *notifyProviderPlugin) Notifier() plugin.Notifier { return stubNotifier{} }

type notifyConsumerPlugin struct {
	stubPlugin
	got plugin.Notifier
}

func (p *notifyConsumerPlugin) SetNotifier(n plugin.Notifier) { p.got = n }

func TestRegistrarAddBackgroundIgnoresNil(t *testing.T) {
	called := false
	reg := NewRegistrar(Targets{
		OnBackground: func(string, func(context.Context, plugin.Host) error) {
			called = true
		},
	})
	reg.AddBackground("nil-task", nil)
	if called {
		t.Fatal("nil background callback must not be registered")
	}
}

func TestMountDoesNotWireSharedNotifier(t *testing.T) {
	provider := &notifyProviderPlugin{stubPlugin: stubPlugin{name: "notify"}}
	consumer := &notifyConsumerPlugin{stubPlugin: stubPlugin{name: "githubflow"}}
	reg := NewRegistrar(Targets{})
	if err := reg.Mount(provider, consumer); err != nil {
		t.Fatal(err)
	}
	if consumer.got != nil {
		t.Fatal("pluginhost Mount must not implicitly wire notifiers")
	}
}

func TestRegistryPropagatesFactoryError(t *testing.T) {
	reg := NewRegistry()
	reg.Register("cron", true, func(raw map[string]any) (plugin.Plugin, error) {
		return nil, errors.New("sync_interval must be > 0")
	})

	_, err := reg.Load(nil)
	if err == nil || !strings.Contains(err.Error(), `plugin "cron"`) {
		t.Fatalf("expected wrapped plugin error, got %v", err)
	}
}
