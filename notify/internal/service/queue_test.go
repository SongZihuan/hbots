package service

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestSendWithoutWebhooksDoesNotQueue(t *testing.T) {
	svc, err := Open(Config{DBPath: filepath.Join(t.TempDir(), "notify.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	if err := svc.Notify(context.Background(), "alice", "ping", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	svc.mu.Lock()
	queued := len(svc.queue)
	svc.mu.Unlock()
	if queued != 0 {
		t.Fatalf("queue retained %d items without webhooks", queued)
	}
}

func TestSendQueuesWhenWebhookLookupFails(t *testing.T) {
	var failures atomic.Int32
	svc, err := Open(Config{DBPath: filepath.Join(t.TempDir(), "notify.db"), OnWebhookError: func(WebhookFailure) { failures.Add(1) }})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if _, err := svc.db.Exec(`DROP TABLE webhooks`); err != nil {
		t.Fatal(err)
	}
	if err := svc.Notify(context.Background(), "alice", "ping", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	svc.mu.Lock()
	queued := len(svc.queue)
	svc.mu.Unlock()
	if queued != 1 {
		t.Fatalf("queued = %d, want 1 (lookup failure must not drop delivery)", queued)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = svc.Run(ctx); close(done) }()
	for end := time.Now().Add(2 * time.Second); failures.Load() == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	cancel()
	<-done
	if failures.Load() == 0 {
		t.Fatal("OnWebhookError not called")
	}
}
