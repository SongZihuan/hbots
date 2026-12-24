package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveEnforcesDirectoryAndFilePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := Save(path, Config{AccessToken: "bg_human", Subject: "human-approver"}); err != nil {
		t.Fatal(err)
	}
	dinfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dinfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", dinfo.Mode().Perm())
	}
	finfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if finfo.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %o, want 0600", finfo.Mode().Perm())
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GatewayURL != DefaultGatewayURL || cfg.AccessToken != "bg_human" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestSaveAndLoadRejectOutOfBandSecrets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := Save(path, Config{AccessToken: "bg_ok"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, secret := range []string{"GITHUB_TOKEN", "NOTIFY_SIGNING_SECRET", "GITHUB_WEBHOOK_SECRET", "github_token"} {
		if strings.Contains(body, secret) {
			t.Fatalf("saved config persisted %s:\n%s", secret, body)
		}
	}
	leaky := "gateway_url: http://127.0.0.1:8080\nGITHUB_TOKEN: ghp_not_allowed\n"
	if err := os.WriteFile(path, []byte(leaky), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected Load to reject GITHUB_TOKEN")
	}
}

func TestSaveChmodsNewlyCreatedParentDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh-client")
	path := filepath.Join(dir, "config.yaml")
	if err := Save(path, Config{AccessToken: "bg_human"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("new parent perm = %o, want 0700", info.Mode().Perm())
	}
}

func TestSaveDoesNotChmodSharedParentDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := Save(path, Config{AccessToken: "bg_human"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("shared parent perm = %o, want 0755", info.Mode().Perm())
	}
	finfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if finfo.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %o, want 0600", finfo.Mode().Perm())
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestResolvePathPrefersFlagThenEnv(t *testing.T) {
	t.Setenv("HBOTS_CONFIG", "/tmp/from-env.yaml")
	got, err := ResolvePath("/tmp/from-flag.yaml")
	if err != nil || got != "/tmp/from-flag.yaml" {
		t.Fatalf("flag path = %q err=%v", got, err)
	}
	got, err = ResolvePath("")
	if err != nil || got != "/tmp/from-env.yaml" {
		t.Fatalf("env path = %q err=%v", got, err)
	}
}

func TestSaveOpsPreservesClientFieldsAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := Save(path, Config{
		GatewayURL:  "http://10.0.0.1:8080",
		AccessToken: "human_tok",
		Profile:     "prod",
		Subject:     "alice",
	}); err != nil {
		t.Fatal(err)
	}
	if err := SaveOps(path, "http://10.0.0.1:9090/", "ops_admin_tok"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %v err=%v, want 0700", info, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %v err=%v, want 0600", info, err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GatewayURL != "http://10.0.0.1:8080" || cfg.AccessToken != "human_tok" || cfg.Profile != "prod" || cfg.Subject != "alice" {
		t.Fatalf("existing client fields clobbered: %+v", cfg)
	}
	if cfg.OpsURL != "http://10.0.0.1:9090" || cfg.OpsToken != "ops_admin_tok" {
		t.Fatalf("ops fields = %+v", cfg)
	}
}

func TestResolveOpsPrecedenceAndMissingOrBadPermConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")

	// Missing config file still works with env/flag/default.
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")
	_, u, tok, err := ResolveOps(path, "", "")
	if err != nil || u != DefaultGatewayURL || tok != "" {
		t.Fatalf("missing config = (%q, %q, %v)", u, tok, err)
	}

	// Config file values.
	if err := SaveOps(path, "http://cfg:9090", "tok-cfg"); err != nil {
		t.Fatal(err)
	}
	_, u, tok, err = ResolveOps(path, "", "")
	if err != nil || u != "http://cfg:9090" || tok != "tok-cfg" {
		t.Fatalf("config values = (%q, %q, %v)", u, tok, err)
	}

	// Env overrides config.
	t.Setenv("HBOTS_OPS_URL", "http://env:9090/")
	t.Setenv("HBOTS_OPS_TOKEN", "tok-env")
	_, u, tok, err = ResolveOps(path, "", "")
	if err != nil || u != "http://env:9090" || tok != "tok-env" {
		t.Fatalf("env override = (%q, %q, %v)", u, tok, err)
	}

	// Flag overrides env and config.
	_, u, tok, err = ResolveOps(path, "http://flag:9090/", "tok-flag")
	if err != nil || u != "http://flag:9090" || tok != "tok-flag" {
		t.Fatalf("flag override = (%q, %q, %v)", u, tok, err)
	}

	// Loose permissions on existing config file must fail.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ResolveOps(path, "", ""); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected 0600 permission error, got %v", err)
	}
}

func TestCheckWritable(t *testing.T) {
	// 1. Non-existent nested parent directory: passes and cleans up created dirs & temp files.
	base := t.TempDir()
	nestedDir := filepath.Join(base, "a", ".hbots")
	nestedPath := filepath.Join(nestedDir, "config.yaml")
	if err := CheckWritable(nestedPath); err != nil {
		t.Fatalf("CheckWritable(nested new path): %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "a")); !os.IsNotExist(err) {
		t.Fatalf("expected CheckWritable not to leave created dirs behind, stat err = %v", err)
	}

	// 2. Existing valid 0600 config file in writable dir: passes and preserves contents.
	validDir := filepath.Join(t.TempDir(), ".hbots")
	validPath := filepath.Join(validDir, "config.yaml")
	if err := Save(validPath, Config{AccessToken: "keep-me"}); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(validPath); err != nil {
		t.Fatalf("CheckWritable(existing valid): %v", err)
	}
	cfg, err := Load(validPath)
	if err != nil || cfg.AccessToken != "keep-me" {
		t.Fatalf("existing config altered: cfg=%+v err=%v", cfg, err)
	}

	// 3. Target path is a directory or ends with path separator.
	if err := CheckWritable(validDir); err == nil || !strings.Contains(err.Error(), "不能是目录") {
		t.Fatalf("CheckWritable(dir) = %v, want directory error", err)
	}
	if err := CheckWritable(filepath.Join(base, "trailing") + string(os.PathSeparator)); err == nil || !strings.Contains(err.Error(), "不能是目录") {
		t.Fatalf("CheckWritable(trailing sep) = %v, want directory error", err)
	}

	// 4. Existing config file has invalid YAML or loose permissions.
	badYAML := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(badYAML, []byte(":::bad\n\t["), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(badYAML); err == nil || !strings.Contains(err.Error(), "读取已有客户端配置失败") {
		t.Fatalf("CheckWritable(bad yaml) = %v, want parse error", err)
	}
	loosePath := filepath.Join(t.TempDir(), "loose.yaml")
	if err := os.WriteFile(loosePath, []byte("gateway_url: http://127.0.0.1:8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(loosePath); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("CheckWritable(0644) = %v, want 0600 error", err)
	}

	// 5. Parent path is a regular file.
	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(filepath.Join(parentFile, "config.yaml")); err == nil {
		t.Fatal("expected error when parent path is a regular file")
	}

	if os.Geteuid() == 0 {
		t.Skip("skipping read-only permission assertions as root")
	}

	// 6. Existing read-only file (0400) inside writable directory.
	roFile := filepath.Join(t.TempDir(), "ro.yaml")
	if err := os.WriteFile(roFile, []byte("gateway_url: http://127.0.0.1:8080\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roFile, 0o600) })
	if err := CheckWritable(roFile); err == nil || !strings.Contains(err.Error(), "不可写") {
		t.Fatalf("CheckWritable(0400 file) = %v, want unwritable file error", err)
	}

	// 7. Read-only parent directory (both direct file and nested subdir).
	roDir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })
	if err := CheckWritable(filepath.Join(roDir, "config.yaml")); err == nil || !strings.Contains(err.Error(), "不可写") {
		t.Fatalf("CheckWritable(ro dir) = %v, want unwritable dir error", err)
	}
	if err := CheckWritable(filepath.Join(roDir, "sub", "config.yaml")); err == nil || !strings.Contains(err.Error(), "创建客户端配置目录失败") {
		t.Fatalf("CheckWritable(nested under ro dir) = %v, want mkdir error", err)
	}
}
