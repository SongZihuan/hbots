package config

import (
	"os"
	"path/filepath"
	"runtime"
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

func TestCheckWritablePreservesDanglingSymlinkParent(t *testing.T) {
	base := t.TempDir()
	danglingTarget := filepath.Join(base, "does-not-exist-target")
	danglingDir := filepath.Join(base, ".hbots")
	if err := os.Symlink(danglingTarget, danglingDir); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}

	// Direct child under dangling symlink parent directory.
	if err := CheckWritable(filepath.Join(danglingDir, "config.yaml")); err == nil || !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("CheckWritable(dangling parent) = %v, want dangling symlink error", err)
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
	if err := CheckWritable(filepath.Join(danglingDir, "nested", "config.yaml")); err == nil || !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("CheckWritable(nested under dangling parent) = %v, want dangling symlink error", err)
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
	if err := CheckWritable(filepath.Join(linkToFile, "config.yaml")); err == nil {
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
	if err := CheckWritable(filepath.Join(validLink, "sub", "config.yaml")); err != nil {
		t.Fatalf("CheckWritable(valid symlink parent): %v", err)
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
		if err := CheckWritable(p); err == nil {
			t.Errorf("CheckWritable(%q) = nil, want error", p)
		}
		if err := Save(p, Config{AccessToken: "tok"}); err == nil {
			t.Errorf("Save(%q) = nil, want error", p)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("Load(%q) = nil, want error", p)
		}
	}

	// Non-canonical but valid file paths must normalize consistently across CheckWritable, Save, and Load.
	uncleanPath := base + sep + "nonexistent-sub" + sep + ".." + sep + "config.yaml"
	cleanPath := filepath.Join(base, "config.yaml")
	if err := CheckWritable(uncleanPath); err != nil {
		t.Fatalf("CheckWritable(%q): %v", uncleanPath, err)
	}
	if err := Save(uncleanPath, Config{AccessToken: "norm_tok", OpsURL: "http://127.0.0.1:9090"}); err != nil {
		t.Fatalf("Save(%q): %v", uncleanPath, err)
	}
	if _, err := os.Stat(cleanPath); err != nil {
		t.Fatalf("expected Save to write cleaned path %q: %v", cleanPath, err)
	}
	cfg, err := Load(uncleanPath)
	if err != nil {
		t.Fatalf("Load(%q): %v", uncleanPath, err)
	}
	if cfg.AccessToken != "norm_tok" || cfg.OpsURL != "http://127.0.0.1:9090" {
		t.Fatalf("loaded config mismatch: %+v", cfg)
	}
}

func TestSaveAndClearClientPreservesOpsAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := SaveOps(path, "http://10.0.0.1:9090/", "ops_admin_tok"); err != nil {
		t.Fatal(err)
	}
	if err := SaveClient(path, "http://10.0.0.1:8080/", "user_tok_96"); err != nil {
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
	if cfg.GatewayURL != "http://10.0.0.1:8080" || cfg.AccessToken != "user_tok_96" {
		t.Fatalf("client fields = %+v", cfg)
	}
	if cfg.OpsURL != "http://10.0.0.1:9090" || cfg.OpsToken != "ops_admin_tok" {
		t.Fatalf("ops fields clobbered: %+v", cfg)
	}

	cleared, err := ClearClient(path)
	if err != nil || !cleared {
		t.Fatalf("ClearClient first = (%v, %v), want (true, nil)", cleared, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file perm after clear = %v err=%v, want 0600", info, err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccessToken != "" {
		t.Fatalf("access_token not cleared: %+v", cfg)
	}
	if cfg.OpsURL != "http://10.0.0.1:9090" || cfg.OpsToken != "ops_admin_tok" {
		t.Fatalf("ops fields clobbered after ClearClient: %+v", cfg)
	}

	// Second ClearClient is idempotent.
	cleared, err = ClearClient(path)
	if err != nil || cleared {
		t.Fatalf("ClearClient second = (%v, %v), want (false, nil)", cleared, err)
	}

	// Missing config file is idempotent and does not create a file.
	missing := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	cleared, err = ClearClient(missing)
	if err != nil || cleared {
		t.Fatalf("ClearClient missing = (%v, %v), want (false, nil)", cleared, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("ClearClient unexpectedly created missing config file: %v", err)
	}
}

func TestResolveClientPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	t.Setenv("HBOTS_URL", "")
	t.Setenv("HBOTS_TOKEN", "")
	t.Setenv("BOTGATE_URL", "")
	t.Setenv("BOTGATE_TOKEN", "")

	_, u, tok, err := ResolveClient(path, "", "")
	if err != nil || u != DefaultGatewayURL || tok != "" {
		t.Fatalf("missing config = (%q, %q, %v)", u, tok, err)
	}

	if err := SaveClient(path, "http://cfg:8080", "tok-cfg"); err != nil {
		t.Fatal(err)
	}
	_, u, tok, err = ResolveClient(path, "", "")
	if err != nil || u != "http://cfg:8080" || tok != "tok-cfg" {
		t.Fatalf("config = (%q, %q, %v)", u, tok, err)
	}

	t.Setenv("BOTGATE_URL", "http://bg:8080/")
	t.Setenv("BOTGATE_TOKEN", "tok-bg")
	_, u, tok, err = ResolveClient(path, "", "")
	if err != nil || u != "http://bg:8080" || tok != "tok-bg" {
		t.Fatalf("BOTGATE env = (%q, %q, %v)", u, tok, err)
	}

	t.Setenv("HBOTS_URL", "http://hbots:8080/")
	t.Setenv("HBOTS_TOKEN", "tok-hbots")
	_, u, tok, err = ResolveClient(path, "", "")
	if err != nil || u != "http://hbots:8080" || tok != "tok-hbots" {
		t.Fatalf("HBOTS env = (%q, %q, %v)", u, tok, err)
	}

	_, u, tok, err = ResolveClient(path, "http://flag:8080/", "tok-flag")
	if err != nil || u != "http://flag:8080" || tok != "tok-flag" {
		t.Fatalf("flag = (%q, %q, %v)", u, tok, err)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ResolveClient(path, "", ""); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected 0600 permission error, got %v", err)
	}
}

func TestShouldCheckPOSIXPerms(t *testing.T) {
	if shouldCheckPOSIXPerms("windows") {
		t.Fatal("shouldCheckPOSIXPerms(windows) = true, want false")
	}
	for _, goos := range []string{"darwin", "linux"} {
		if !shouldCheckPOSIXPerms(goos) {
			t.Fatalf("shouldCheckPOSIXPerms(%q) = false, want true", goos)
		}
	}
}

func TestCheckPermsForOSWindowsSkipsPOSIXBits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")

	// Missing file still fails on Windows.
	if err := checkPermsForOS(path, "windows"); !os.IsNotExist(err) {
		t.Fatalf("checkPermsForOS(missing, windows) = %v, want os.IsNotExist", err)
	}

	// Directory path still fails on Windows.
	if err := checkPermsForOS(dir, "windows"); err == nil || !strings.Contains(err.Error(), "不能是目录") {
		t.Fatalf("checkPermsForOS(dir, windows) = %v, want directory error", err)
	}

	// Loose file and directory permissions are skipped on Windows but rejected on Linux.
	if err := os.WriteFile(path, []byte("gateway_url: http://127.0.0.1:8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkPermsForOS(path, "windows"); err != nil {
		t.Fatalf("checkPermsForOS(0644 file in 0755 dir, windows) = %v, want nil", err)
	}
	if runtime.GOOS != "windows" {
		if err := checkPermsForOS(path, "linux"); err == nil || !strings.Contains(err.Error(), "0600") {
			t.Fatalf("checkPermsForOS(0644 file, linux) = %v, want 0600 error", err)
		}
	}

	// Tight file with loose .hbots directory is skipped on Windows but rejected on Linux.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkPermsForOS(path, "windows"); err != nil {
		t.Fatalf("checkPermsForOS(0600 file in 0755 dir, windows) = %v, want nil", err)
	}
	if runtime.GOOS != "windows" {
		if err := checkPermsForOS(path, "linux"); err == nil || !strings.Contains(err.Error(), "0700") {
			t.Fatalf("checkPermsForOS(0755 dir, linux) = %v, want 0700 error", err)
		}

		// Tight file and tight .hbots directory pass on Linux.
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := checkPermsForOS(path, "linux"); err != nil {
			t.Fatalf("checkPermsForOS(0600 file in 0700 dir, linux) = %v, want nil", err)
		}
	}
}
