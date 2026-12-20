package supervisor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartAsyncWaitReturnsAfterCancel(t *testing.T) {
	sup := New()
	var stopped atomic.Bool
	sup.Add("lifecycle", func(ctx context.Context) error {
		<-ctx.Done()
		stopped.Store(true)
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	sup.StartAsync(ctx)
	cancel()

	done := make(chan struct{})
	go func() {
		sup.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait blocked after StartAsync context was cancelled")
	}
	if !stopped.Load() {
		t.Fatal("expected lifecycle task to observe cancellation before Wait returned")
	}
}
