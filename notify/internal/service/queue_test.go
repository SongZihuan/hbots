package service_test

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	notify "github.com/SongZihuan/hbots/notify/internal/service"
	_ "modernc.org/sqlite"
)

func TestSendQueuesWhenWebhookLookupFails(t *testing.T) {
	var failures atomic.Int32
	svc, dbPath := openNotify(t, notify.Config{OnWebhookError: func(notify.WebhookFailure) { failures.Add(1) }})

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE webhooks`); err != nil {
		t.Fatalf("drop webhooks: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	if err := svc.Notify(context.Background(), "alice", "ping", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = svc.Run(ctx); close(done) }()
	for end := time.Now().Add(2 * time.Second); failures.Load() == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	cancel()
	<-done
	if failures.Load() == 0 {
		t.Fatal("OnWebhookError not called: lookup failure must keep the message queued for background delivery")
	}
}
