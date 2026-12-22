package plugin_test

import (
	"context"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

func TestAdaptBackgroundNilIsSafeNoop(t *testing.T) {
	t.Parallel()

	adapted := plugin.AdaptBackground(nil)
	if adapted == nil {
		t.Fatal("AdaptBackground(nil) returned a nil callback")
	}
	if err := adapted(context.Background(), nil); err != nil {
		t.Fatalf("AdaptBackground(nil) noop: %v", err)
	}
}

func TestStdlibConsumerInterfacesAreImplicit(t *testing.T) {
	t.Parallel()

	var lookup plugin.SecretLookup = stdlibLookup{}
	if _, err := lookup.Get(context.Background(), "token"); err != nil {
		t.Fatalf("SecretLookup: %v", err)
	}

	var namespaced plugin.NamespacedSecretLookup = stdlibNamespaced{}
	if _, err := namespaced.Get(context.Background(), "vault", "token"); err != nil {
		t.Fatalf("NamespacedSecretLookup: %v", err)
	}

	var loop plugin.BackgroundLoop = func(context.Context) error { return nil }
	if err := loop(context.Background()); err != nil {
		t.Fatalf("BackgroundLoop: %v", err)
	}

	var host plugin.BackgroundHost = &stdlibBackgroundHost{}
	host.AddBackground("loop", loop)

	var sink plugin.EventSink = stdlibEvents{}
	if err := sink.Publish(context.Background(), "work.replied", "w1", map[string]any{"ok": true}); err != nil {
		t.Fatalf("EventSink: %v", err)
	}

	var handler plugin.EventHandler = stdlibEvents{}
	if err := handler.Handle(context.Background(), "work.replied", "w1", map[string]any{"ok": true}); err != nil {
		t.Fatalf("EventHandler: %v", err)
	}

	var notify plugin.NotifySink = stdlibNotify{}
	if err := notify.Notify(context.Background(), "ops", "work_assigned", map[string]any{"id": "w1"}); err != nil {
		t.Fatalf("NotifySink: %v", err)
	}

	ref := plugin.SecretRef{Namespace: "env", Key: "TOKEN"}
	if ref.Redacted() != "<secret:env.TOKEN>" {
		t.Fatalf("aliased SecretRef.Redacted() = %q", ref.Redacted())
	}
}

type stdlibLookup struct{}

func (stdlibLookup) Get(context.Context, string) (string, error) { return "v", nil }

type stdlibNamespaced struct{}

func (stdlibNamespaced) Get(context.Context, string, string) (string, error) { return "v", nil }

type stdlibBackgroundHost struct{}

func (stdlibBackgroundHost) AddBackground(string, func(context.Context) error) {}

type stdlibEvents struct{}

func (stdlibEvents) Publish(context.Context, string, string, map[string]any) error { return nil }
func (stdlibEvents) Handle(context.Context, string, string, map[string]any) error  { return nil }

type stdlibNotify struct{}

func (stdlibNotify) Notify(context.Context, string, string, map[string]any) error { return nil }
