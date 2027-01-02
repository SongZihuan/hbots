package contract_test

import (
	"context"
	"errors"
	"testing"

	"github.com/SongZihuan/hbots/contract"
)

func TestAdaptBackgroundNilIsSafeNoop(t *testing.T) {
	t.Parallel()

	adapted := contract.AdaptBackground(nil)
	if adapted == nil {
		t.Fatal("AdaptBackground(nil) returned a nil callback")
	}
	if err := adapted(context.Background(), nil); err != nil {
		t.Fatalf("AdaptBackground(nil) noop: %v", err)
	}
}

func TestAdaptBackgroundForwardsLoopError(t *testing.T) {
	t.Parallel()

	want := errors.New("loop failed")
	adapted := contract.AdaptBackground(func(context.Context) error { return want })
	if err := adapted(context.Background(), nil); !errors.Is(err, want) {
		t.Fatalf("AdaptBackground error = %v, want %v", err, want)
	}
}

func TestStdlibConsumerInterfacesAreImplicit(t *testing.T) {
	t.Parallel()

	var lookup contract.SecretLookup = stdlibLookup{}
	if _, err := lookup.Get(context.Background(), "token"); err != nil {
		t.Fatalf("SecretLookup: %v", err)
	}

	var namespaced contract.NamespacedSecretLookup = stdlibNamespaced{}
	if _, err := namespaced.Get(context.Background(), "vault", "token"); err != nil {
		t.Fatalf("NamespacedSecretLookup: %v", err)
	}

	var provider contract.ValueProvider = stdlibLookup{}
	if _, err := provider.Get(context.Background(), "token"); err != nil {
		t.Fatalf("ValueProvider: %v", err)
	}

	var resolver contract.ValueResolver = stdlibNamespaced{}
	if _, err := resolver.Get(context.Background(), "vault", "token"); err != nil {
		t.Fatalf("ValueResolver: %v", err)
	}

	var loop contract.BackgroundLoop = func(context.Context) error { return nil }
	if err := loop(context.Background()); err != nil {
		t.Fatalf("BackgroundLoop: %v", err)
	}

	var host contract.BackgroundHost = &stdlibBackgroundHost{}
	host.AddBackground("loop", loop)

	var sink contract.EventSink = stdlibEvents{}
	if err := sink.Publish(context.Background(), "work.replied", "w1", map[string]any{"ok": true}); err != nil {
		t.Fatalf("EventSink: %v", err)
	}

	var handler contract.EventHandler = stdlibEvents{}
	if err := handler.Handle(context.Background(), "work.replied", "w1", map[string]any{"ok": true}); err != nil {
		t.Fatalf("EventHandler: %v", err)
	}

	var notify contract.NotifySink = stdlibNotify{}
	if err := notify.Notify(context.Background(), "ops", "work_assigned", map[string]any{"id": "w1"}); err != nil {
		t.Fatalf("NotifySink: %v", err)
	}

	var notifier contract.Notifier = stdlibNotify{}
	if err := notifier.Notify(context.Background(), "ops", "work_assigned", map[string]any{"id": "w1"}); err != nil {
		t.Fatalf("Notifier: %v", err)
	}
}

func TestStepNamespaceBinderOptional(t *testing.T) {
	t.Parallel()

	var binder contract.StepNamespaceBinder = boundStep{}
	got := binder.BoundNamespaces()
	if len(got) != 2 || got[0] != "vars" || got[1] != "secrets" {
		t.Fatalf("BoundNamespaces() = %v", got)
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

type boundStep struct{}

func (boundStep) BoundNamespaces() []string { return []string{"vars", "secrets"} }
