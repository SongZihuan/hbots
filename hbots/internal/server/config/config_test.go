package config_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

func TestPublicURLValidationAndNormalization(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "whitespace", raw: "   ", want: ""},
		{name: "http_ip_port", raw: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "https_domain", raw: "https://example.com", want: "https://example.com"},
		{name: "trailing_slash", raw: "https://example.com/", want: "https://example.com"},
		{name: "uppercase_scheme_and_slash", raw: "HTTPS://example.com:8443/", want: "https://example.com:8443"},
		{name: "ipv6_with_slash", raw: "http://[::1]:8080/", want: "http://[::1]:8080"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			cfg := loadWithPublicURL(t, tc.raw)
			if cfg.Server.HTTP.PublicURL != tc.want {
				t.Fatalf("public_url = %q, want %q", cfg.Server.HTTP.PublicURL, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "ftp_scheme", raw: "ftp://example.com"},
		{name: "missing_scheme", raw: "example.com"},
		{name: "missing_host", raw: "https://"},
		{name: "port_only", raw: "https://:8080"},
		{name: "userinfo", raw: "https://user:pass@example.com"},
		{name: "path", raw: "https://example.com/mcp"},
		{name: "double_slash_path", raw: "https://example.com//"},
		{name: "query", raw: "https://example.com?a=1"},
		{name: "empty_query", raw: "https://example.com?"},
		{name: "fragment", raw: "https://example.com#frag"},
		{name: "empty_fragment", raw: "https://example.com#"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeKeys(t, dir)
			cfgPath := filepath.Join(dir, "config.yaml")
			yamlBody := fmt.Sprintf("workspace: .\nserver:\n  http:\n    public_url: %q\n", tc.raw)
			if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := config.LoadFile(cfgPath)
			if err == nil {
				t.Fatalf("expected error for public_url=%q", tc.raw)
			}
			if !strings.Contains(err.Error(), "server.http.public_url") {
				t.Fatalf("error %q must mention server.http.public_url", err.Error())
			}

			cfg := testConfig(t)
			cfg.Server.HTTP.Addr = ":8080"
			cfg.Server.HTTP.PublicURL = tc.raw
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "server.http.public_url") {
				t.Fatalf("Validate(%q) = %v, want error mentioning server.http.public_url", tc.raw, err)
			}
		})
	}
}

func loadWithPublicURL(t *testing.T, raw string) config.Config {
	t.Helper()
	dir := t.TempDir()
	writeKeys(t, dir)
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlBody := fmt.Sprintf("workspace: .\nserver:\n  http:\n    public_url: %q\n", raw)
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFile(public_url=%q): %v", raw, err)
	}
	return cfg
}

func TestLoadHookConfig(t *testing.T) {
	dir := t.TempDir()
	writeKeys(t, dir)
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlBody := `workspace: .
hook:
  max_body_bytes: 2048
  endpoints:
    - name: telegram
      secret_header: X-Telegram-Bot-Api-Secret-Token
      secret_name: telegram_webhook_secret
      dedup_path: update_id
      pipeline: hook.telegram
server:
  http:
    hook_addr: " 127.0.0.1:8081 "
`
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if cfg.Hook.DBPath != filepath.Join(dir, "data", "hook.db") {
		t.Fatalf("hook db_path = %q", cfg.Hook.DBPath)
	}
	if cfg.Hook.MaxBodyBytes != 2048 {
		t.Fatalf("max_body_bytes = %d", cfg.Hook.MaxBodyBytes)
	}
	if cfg.Server.HTTP.HookAddr != "127.0.0.1:8081" {
		t.Fatalf("hook_addr = %q", cfg.Server.HTTP.HookAddr)
	}
	if len(cfg.Hook.Endpoints) != 1 || cfg.Hook.Endpoints[0].SecretName != "telegram_webhook_secret" {
		t.Fatalf("endpoints = %#v", cfg.Hook.Endpoints)
	}
}

func TestHookAddrRequiresEndpoints(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.HTTP.Addr = ":8080"
	cfg.Server.HTTP.HookAddr = "127.0.0.1:8081"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "hook") {
		t.Fatalf("Validate = %v, want hook error", err)
	}
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	return config.Config{
		Kernel: config.KernelConfig{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    filepath.Join(dir, "pipelines"),
		},
		Auth:   config.AuthConfig{DBPath: filepath.Join(dir, "auth.db"), SignKey: bytes.Repeat([]byte("s"), 32)},
		Secret: config.SecretConfig{DBPath: filepath.Join(dir, "secret.db"), Namespace: "secret", MasterKey: bytes.Repeat([]byte("m"), 32), PrivateKey: bytes.Repeat([]byte("p"), 32)},
		Ticket: config.TicketConfig{DBPath: filepath.Join(dir, "ticket.db")},
		Notify: config.NotifyConfig{DBPath: filepath.Join(dir, "notify.db")},
		Cron:   config.CronConfig{DBPath: filepath.Join(dir, "cron.db")},
	}
}

func writeKeys(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, fill := range map[string]byte{"auth.sign": 's', "secret.master": 'm', "secret.private": 'p'} {
		if err := os.WriteFile(filepath.Join(dir, "keys", name), bytes.Repeat([]byte{fill}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
