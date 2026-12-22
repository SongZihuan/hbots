package plugin

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
)

// SecretLookup resolves a secret key from one backend.
type SecretLookup = contract.SecretLookup

// NamespacedSecretLookup resolves secrets by namespace and key.
type NamespacedSecretLookup = contract.NamespacedSecretLookup

// BackgroundLoop is a supervised in-process loop.
type BackgroundLoop = contract.BackgroundLoop

// BackgroundHost registers stdlib background loops.
type BackgroundHost = contract.BackgroundHost

// EventSink publishes an event.
type EventSink = contract.EventSink

// EventHandler consumes an event.
type EventHandler = contract.EventHandler

// NotifySink delivers a notification.
type NotifySink = contract.NotifySink

// AdaptBackground converts a stdlib loop into the plugin Registrar background callback.
func AdaptBackground(fn BackgroundLoop) func(ctx context.Context, host Host) error {
	inner := contract.AdaptBackground(fn)
	return func(ctx context.Context, host Host) error {
		return inner(ctx, host)
	}
}
