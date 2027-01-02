package supervisor_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/supervisor"
)

func TestAddDuringSnapshotDoesNotRace(t *testing.T) {
	sup := supervisor.New()
	sup.Add("base", func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	sup.StartAsync(ctx)

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			sup.Add("late", func(context.Context) error { return nil })
		}
		close(done)
	}()
	<-done
	cancel()
	sup.Wait()
}

func TestStartAsyncWaitReturnsAfterCancel(t *testing.T) {
	sup := supervisor.New()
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
