package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

type sampleHTTPConfig struct {
	Addr              string        `koanf:"addr"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout"`
}

type samplePluginSpec struct {
	Enabled *bool          `koanf:"enabled"`
	Config  map[string]any `koanf:"config"`
}

type sampleRootConfig struct {
	HTTP    sampleHTTPConfig            `koanf:"http"`
	Plugins map[string]samplePluginSpec `koanf:"plugins"`
}

type sampleCronConfig struct {
	DBPath       string        `koanf:"db_path"`
	SyncInterval time.Duration `koanf:"sync_interval"`
}

func TestFourLayerPrecedenceAndPluginEnvelope(t *testing.T) {
	tmp := t.TempDir()
	cfgFile := filepath.Join(tmp, "botgate.yaml")
	yamlContent := `
http:
  addr: ":9000"
  read_header_timeout: 15s
plugins:
  cron:
    enabled: true
    config:
      sync_interval: 12s
`
	if err := os.WriteFile(cfgFile, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	// Layer 3: Env overrides file
	t.Setenv("BOTGATE_HTTP__ADDR", ":9100")
	t.Setenv("BOTGATE_PLUGINS__CRON__CONFIG__SYNC_INTERVAL", "20s")

	// Layer 4a: CLI flag uses koanf dotted path directly; untouched flag must NOT overwrite file value.
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.String("http.addr", ":8080", "addr")
	fs.Duration("http.read_header_timeout", 10*time.Second, "timeout")
	if err := fs.Parse([]string{"--http.addr", ":9200"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}

	defaults := sampleRootConfig{
		HTTP: sampleHTTPConfig{
			Addr:              ":8080",
			ReadHeaderTimeout: 10 * time.Second,
		},
	}

	got, err := config.Load(defaults,
		config.WithFile(cfgFile),
		config.WithFlagSet(fs),
		config.WithSetOverrides([]string{
			"plugins.cron.config.sync_interval=30s",
			"plugins.cron.enabled=false",
		}),
	)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if got.HTTP.Addr != ":9200" {
		t.Fatalf("expected CLI flag to win for http.addr=:9200, got %q", got.HTTP.Addr)
	}
	if got.HTTP.ReadHeaderTimeout != 15*time.Second {
		t.Fatalf("expected file value for read_header_timeout=15s, got %v", got.HTTP.ReadHeaderTimeout)
	}

	spec, ok := got.Plugins["cron"]
	if !ok || spec.Enabled == nil || *spec.Enabled != false {
		t.Fatalf("expected plugins.cron.enabled=false from --set, got %+v", spec)
	}

	cronCfg, err := config.Decode(spec.Config, sampleCronConfig{
		DBPath:       "./data/cron.db",
		SyncInterval: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Decode cron config failed: %v", err)
	}
	if cronCfg.DBPath != "./data/cron.db" {
		t.Fatalf("expected default DBPath preserved, got %q", cronCfg.DBPath)
	}
	if cronCfg.SyncInterval != 30*time.Second {
		t.Fatalf("expected --set override sync_interval=30s, got %v", cronCfg.SyncInterval)
	}
}

func TestDecodeNilPreservesDefaults(t *testing.T) {
	def := sampleCronConfig{DBPath: "./data/cron.db", SyncInterval: 5 * time.Second}
	got, err := config.Decode(nil, def)
	if err != nil {
		t.Fatalf("Decode nil failed: %v", err)
	}
	if got != def {
		t.Fatalf("expected defaults %+v, got %+v", def, got)
	}
}
