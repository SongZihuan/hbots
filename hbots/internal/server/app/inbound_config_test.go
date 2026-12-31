package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

func TestLoadInboundConfig(t *testing.T) {
	dir := t.TempDir()
	writeKeys(t, dir)
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlBody := `workspace: .
inbound:
  max_body_bytes: 2048
  endpoints:
    - name: telegram
      secret_header: X-Telegram-Bot-Api-Secret-Token
      secret_name: telegram_webhook_secret
      dedup_path: update_id
      pipeline: inbound.telegram
server:
  http:
    inbound_addr: " 127.0.0.1:8081 "
`
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Inbound.DBPath != filepath.Join(dir, "data", "inbound.db") {
		t.Fatalf("inbound db_path = %q", cfg.Inbound.DBPath)
	}
	if cfg.Inbound.MaxBodyBytes != 2048 {
		t.Fatalf("max_body_bytes = %d", cfg.Inbound.MaxBodyBytes)
	}
	if cfg.Server.HTTP.InboundAddr != "127.0.0.1:8081" {
		t.Fatalf("inbound_addr = %q", cfg.Server.HTTP.InboundAddr)
	}
	if len(cfg.Inbound.Endpoints) != 1 || cfg.Inbound.Endpoints[0].SecretName != "telegram_webhook_secret" {
		t.Fatalf("endpoints = %#v", cfg.Inbound.Endpoints)
	}
}

func TestInboundAddrRequiresEndpoints(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.HTTP.Addr = ":8080"
	cfg.Server.HTTP.InboundAddr = "127.0.0.1:8081"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "inbound") {
		t.Fatalf("Validate = %v, want inbound error", err)
	}
}
