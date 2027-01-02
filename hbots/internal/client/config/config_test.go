package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
)

func TestSaveEnforcesDirectoryAndFilePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := config.Save(path, config.Config{AccessToken: "bg_human"}); err != nil {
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
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GatewayURL != config.DefaultGatewayURL || cfg.AccessToken != "bg_human" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestSaveAndLoadRejectOutOfBandSecrets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := config.Save(path, config.Config{AccessToken: "bg_ok"}); err != nil {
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
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected config.Load to reject GITHUB_TOKEN")
	}
}

func TestSaveChmodsNewlyCreatedParentDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh-client")
	path := filepath.Join(dir, "config.yaml")
	if err := config.Save(path, config.Config{AccessToken: "bg_human"}); err != nil {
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
	if err := config.Save(path, config.Config{AccessToken: "bg_human"}); err != nil {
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
	if _, err := config.Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestResolvePathPrefersFlagThenEnv(t *testing.T) {
	t.Setenv("HBOTS_CONFIG", "/tmp/from-env.yaml")
	got, err := config.ResolvePath("/tmp/from-flag.yaml")
	if err != nil || got != "/tmp/from-flag.yaml" {
		t.Fatalf("flag path = %q err=%v", got, err)
	}
	got, err = config.ResolvePath("")
	if err != nil || got != "/tmp/from-env.yaml" {
		t.Fatalf("env path = %q err=%v", got, err)
	}
}

func TestCheckWritable(t *testing.T) {
	// 1. Non-existent nested parent directory: passes and cleans up created dirs & temp files.
	base := t.TempDir()
	nestedDir := filepath.Join(base, "a", ".hbots")
	nestedPath := filepath.Join(nestedDir, "config.yaml")
	if err := config.CheckWritable(nestedPath); err != nil {
		t.Fatalf("config.CheckWritable(nested new path): %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "a")); !os.IsNotExist(err) {
		t.Fatalf("expected config.CheckWritable not to leave created dirs behind, stat err = %v", err)
	}

	// 2. Existing valid 0600 config file in writable dir: passes and preserves contents.
	validDir := filepath.Join(t.TempDir(), ".hbots")
	validPath := filepath.Join(validDir, "config.yaml")
	if err := config.Save(validPath, config.Config{AccessToken: "keep-me"}); err != nil {
		t.Fatal(err)
	}
	if err := config.CheckWritable(validPath); err != nil {
		t.Fatalf("config.CheckWritable(existing valid): %v", err)
	}
	cfg, err := config.Load(validPath)
	if err != nil || cfg.AccessToken != "keep-me" {
		t.Fatalf("existing config altered: cfg=%+v err=%v", cfg, err)
	}

	// 3. Target path is a directory or ends with path separator.
	if err := config.CheckWritable(validDir); err == nil || !strings.Contains(err.Error(), "不能是目录") {
		t.Fatalf("config.CheckWritable(dir) = %v, want directory error", err)
	}
	if err := config.CheckWritable(filepath.Join(base, "trailing") + string(os.PathSeparator)); err == nil || !strings.Contains(err.Error(), "不能是目录") {
		t.Fatalf("config.CheckWritable(trailing sep) = %v, want directory error", err)
	}

	// 4. Existing config file has invalid YAML or loose permissions.
	badYAML := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(badYAML, []byte(":::bad\n\t["), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.CheckWritable(badYAML); err == nil || !strings.Contains(err.Error(), "读取已有客户端配置失败") {
		t.Fatalf("config.CheckWritable(bad yaml) = %v, want parse error", err)
	}
	loosePath := filepath.Join(t.TempDir(), "loose.yaml")
	if err := os.WriteFile(loosePath, []byte("gateway_url: http://127.0.0.1:8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := config.CheckWritable(loosePath); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("config.CheckWritable(0644) = %v, want 0600 error", err)
	}

	// 5. Parent path is a regular file.
	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.CheckWritable(filepath.Join(parentFile, "config.yaml")); err == nil {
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
	if err := config.CheckWritable(roFile); err == nil || !strings.Contains(err.Error(), "不可写") {
		t.Fatalf("config.CheckWritable(0400 file) = %v, want unwritable file error", err)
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
	if err := config.CheckWritable(filepath.Join(roDir, "config.yaml")); err == nil || !strings.Contains(err.Error(), "不可写") {
		t.Fatalf("config.CheckWritable(ro dir) = %v, want unwritable dir error", err)
	}
	if err := config.CheckWritable(filepath.Join(roDir, "sub", "config.yaml")); err == nil || !strings.Contains(err.Error(), "创建客户端配置目录失败") {
		t.Fatalf("config.CheckWritable(nested under ro dir) = %v, want mkdir error", err)
	}
}

func TestCheckWritablePreservesDanglingSymlinkParent(t *testing.T) {
	base := t.TempDir()
	danglingTarget := filepath.Join(base, "does-not-exist-target")
	danglingDir := filepath.Join(base, ".hbots")
	if err := os.Symlink(danglingTarget, danglingDir); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}

	// Direct child under dangling symlink parent directory.
	if err := config.CheckWritable(filepath.Join(danglingDir, "config.yaml")); err == nil || !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("config.CheckWritable(dangling parent) = %v, want dangling symlink error", err)
	}
	linfo, err := os.Lstat(danglingDir)
	if err != nil {
		t.Fatalf("dangling symlink was unexpectedly deleted or inaccessible: %v", err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to remain a symlink, got mode %v", danglingDir, linfo.Mode())
	}
	if gotTarget, err := os.Readlink(danglingDir); err != nil || gotTarget != danglingTarget {
		t.Fatalf("dangling symlink target = %q err=%v, want %q", gotTarget, err, danglingTarget)
	}

	// Nested descendant under dangling symlink ancestor directory.
	if err := config.CheckWritable(filepath.Join(danglingDir, "nested", "config.yaml")); err == nil || !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("config.CheckWritable(nested under dangling parent) = %v, want dangling symlink error", err)
	}
	if linfo, err := os.Lstat(danglingDir); err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dangling symlink altered after nested check: info=%v err=%v", linfo, err)
	}

	// Symlink pointing to a regular file must also fail without being deleted.
	regFile := filepath.Join(base, "regular-file")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkToFile := filepath.Join(base, "link-to-file")
	if err := os.Symlink(regFile, linkToFile); err != nil {
		t.Fatalf("os.Symlink(file): %v", err)
	}
	if err := config.CheckWritable(filepath.Join(linkToFile, "config.yaml")); err == nil {
		t.Fatal("expected error when parent is a symlink to a regular file")
	}
	if linfo, err := os.Lstat(linkToFile); err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink to file altered: info=%v err=%v", linfo, err)
	}

	// Valid symlink pointing to an existing writable directory succeeds and is preserved.
	realDir := filepath.Join(base, "real-dir")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	validLink := filepath.Join(base, "valid-link")
	if err := os.Symlink(realDir, validLink); err != nil {
		t.Fatalf("os.Symlink(dir): %v", err)
	}
	if err := config.CheckWritable(filepath.Join(validLink, "sub", "config.yaml")); err != nil {
		t.Fatalf("config.CheckWritable(valid symlink parent): %v", err)
	}
	if linfo, err := os.Lstat(validLink); err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("valid symlink altered: info=%v err=%v", linfo, err)
	}
	if _, err := os.Lstat(filepath.Join(realDir, "sub")); !os.IsNotExist(err) {
		t.Fatalf("expected temporary subdir under symlink target to be cleaned up, lstat err = %v", err)
	}
}

func TestConfigPathValidationAndNormalization(t *testing.T) {
	base := t.TempDir()
	sep := string(os.PathSeparator)

	invalidPaths := []string{
		"",
		"   ",
		sep,
		".",
		"..",
		sep + ".",
		sep + "..",
		base + sep,
		base + sep + ".",
		base + sep + "..",
		filepath.Join(base, "missing") + sep,
		filepath.Join(base, "missing") + sep + ".",
		filepath.Join(base, "missing") + sep + "..",
		filepath.Join(base, "missing") + sep + "." + sep,
		filepath.Join(base, "missing") + sep + ".." + sep,
	}
	for _, p := range invalidPaths {
		if err := config.CheckWritable(p); err == nil {
			t.Errorf("config.CheckWritable(%q) = nil, want error", p)
		}
		if err := config.Save(p, config.Config{AccessToken: "tok"}); err == nil {
			t.Errorf("config.Save(%q) = nil, want error", p)
		}
		if _, err := config.Load(p); err == nil {
			t.Errorf("config.Load(%q) = nil, want error", p)
		}
	}

	// Non-canonical but valid file paths must normalize consistently across config.CheckWritable, config.Save, and Load.
	uncleanPath := base + sep + "nonexistent-sub" + sep + ".." + sep + "config.yaml"
	cleanPath := filepath.Join(base, "config.yaml")
	if err := config.CheckWritable(uncleanPath); err != nil {
		t.Fatalf("config.CheckWritable(%q): %v", uncleanPath, err)
	}
	if err := config.Save(uncleanPath, config.Config{AccessToken: "norm_tok", GatewayURL: "http://127.0.0.1:9090"}); err != nil {
		t.Fatalf("config.Save(%q): %v", uncleanPath, err)
	}
	if _, err := os.Stat(cleanPath); err != nil {
		t.Fatalf("expected config.Save to write cleaned path %q: %v", cleanPath, err)
	}
	cfg, err := config.Load(uncleanPath)
	if err != nil {
		t.Fatalf("config.Load(%q): %v", uncleanPath, err)
	}
	if cfg.AccessToken != "norm_tok" || cfg.GatewayURL != "http://127.0.0.1:9090" {
		t.Fatalf("loaded config mismatch: %+v", cfg)
	}
}

func TestResolveClientPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	t.Setenv("HBOTS_URL", "")
	t.Setenv("HBOTS_TOKEN", "")

	_, u, tok, err := config.ResolveClient(path, "", "")
	if err != nil || u != config.DefaultGatewayURL || tok != "" {
		t.Fatalf("missing config = (%q, %q, %v)", u, tok, err)
	}

	if err := config.SaveClient(path, "http://cfg:8080", "tok-cfg"); err != nil {
		t.Fatal(err)
	}
	_, u, tok, err = config.ResolveClient(path, "", "")
	if err != nil || u != "http://cfg:8080" || tok != "tok-cfg" {
		t.Fatalf("config = (%q, %q, %v)", u, tok, err)
	}

	t.Setenv("HBOTS_URL", "http://hbots:8080/")
	t.Setenv("HBOTS_TOKEN", "tok-hbots")
	_, u, tok, err = config.ResolveClient(path, "", "")
	if err != nil || u != "http://hbots:8080" || tok != "tok-hbots" {
		t.Fatalf("HBOTS env = (%q, %q, %v)", u, tok, err)
	}

	_, u, tok, err = config.ResolveClient(path, "http://flag:8080/", "tok-flag")
	if err != nil || u != "http://flag:8080" || tok != "tok-flag" {
		t.Fatalf("flag = (%q, %q, %v)", u, tok, err)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := config.ResolveClient(path, "", ""); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected 0600 permission error, got %v", err)
	}
}

func TestLoadEnforcesPOSIXPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not checked on Windows")
	}
	dir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("gateway_url: http://127.0.0.1:8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("Load(0644 file) = %v, want 0600 error", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("Load(0755 .hbots dir) = %v, want 0700 error", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err != nil {
		t.Fatalf("Load(0600 file in 0700 dir) = %v, want nil", err)
	}
}
