package cron_test

import (
	"testing"
	"time"

	"github.com/SongZihuan/hbots/cron"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (cron.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", SyncInterval: -time.Second}).Validate(); err == nil {
		t.Fatal("expected negative sync_interval to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db"}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}
