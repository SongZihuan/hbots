package service

import (
	"context"
	"path/filepath"
	"testing"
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
