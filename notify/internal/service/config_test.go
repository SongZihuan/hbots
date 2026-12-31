package service_test

import (
	"testing"
	"time"

	notify "github.com/SongZihuan/hbots/notify/internal/service"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (notify.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (notify.Config{DBPath: "   "}).Validate(); err == nil {
		t.Fatal("expected blank db_path to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db"}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
	for _, path := range []string{":memory:", "file:notify.db", "notify.db?mode=memory"} {
		if err := (notify.Config{DBPath: path}).Validate(); err == nil {
			t.Fatalf("expected db_path %q to fail Validate", path)
		}
	}
	if err := (notify.Config{DBPath: "./data/notify.db", WebhookTimeout: -time.Second}).Validate(); err == nil {
		t.Fatal("expected negative webhook_timeout to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db", Webhooks: []notify.WebhookConfig{{URL: "  "}}}).Validate(); err == nil {
		t.Fatal("expected blank webhook url to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db", WebhookMaxRetries: -1}).Validate(); err == nil {
		t.Fatal("expected negative webhook_max_retries to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db", WebhookRetryInitialInterval: -time.Second}).Validate(); err == nil {
		t.Fatal("expected negative webhook_retry_initial_interval to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db", Webhooks: []notify.WebhookConfig{{URL: "https://example.test", Secret: "not-a-secret"}}}).Validate(); err == nil {
		t.Fatal("expected invalid webhook secret to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db", Webhooks: []notify.WebhookConfig{{URL: "https://example.test/bot{secret}/send"}}}).Validate(); err == nil {
		t.Fatal("expected placeholder url without secret to fail Validate")
	}
	if err := (notify.Config{DBPath: "./data/notify.db", Webhooks: []notify.WebhookConfig{{URL: "https://example.test/bot{secret}/send", Secret: "bot-token"}}}).Validate(); err != nil {
		t.Fatalf("placeholder webhook secret should skip Standard Webhooks format: %v", err)
	}
}
