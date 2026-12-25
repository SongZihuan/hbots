package app_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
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
			_, err := app.Load(cfgPath)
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

func loadWithPublicURL(t *testing.T, raw string) app.Config {
	t.Helper()
	dir := t.TempDir()
	writeKeys(t, dir)
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlBody := fmt.Sprintf("workspace: .\nserver:\n  http:\n    public_url: %q\n", raw)
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load(public_url=%q): %v", raw, err)
	}
	return cfg
}
