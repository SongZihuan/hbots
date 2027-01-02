package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/ops/config"
)

func TestDefaultPathAndResolvePrecedence(t *testing.T) {
	t.Setenv(config.EnvConfigPath, "")
	t.Setenv(config.EnvOpsURL, "")
	t.Setenv(config.EnvOpsToken, "")

	def, err := config.ResolvePath("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(def), "/.hbots/ops.yaml") {
		t.Fatalf("default ops config path = %q, want suffix /.hbots/ops.yaml", def)
	}

	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "ops.yaml")
	if err := config.SaveOps(path, "http://file:8080/", "tok-file"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("dir perm = %v err=%v, want 0700", info, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("file perm = %v err=%v, want 0600", info, err)
		}
	}

	_, url, tok, err := config.Resolve(path, "", "")
	if err != nil || url != "http://file:8080" || tok != "tok-file" {
		t.Fatalf("file resolve = (%q, %q, %v)", url, tok, err)
	}

	t.Setenv(config.EnvOpsURL, "http://env:9090/")
	t.Setenv(config.EnvOpsToken, "tok-env")
	_, url, tok, err = config.Resolve(path, "", "")
	if err != nil || url != "http://env:9090" || tok != "tok-env" {
		t.Fatalf("env resolve = (%q, %q, %v)", url, tok, err)
	}

	_, url, tok, err = config.Resolve(path, "http://flag:7070/", "tok-flag")
	if err != nil || url != "http://flag:7070" || tok != "tok-flag" {
		t.Fatalf("flag resolve = (%q, %q, %v)", url, tok, err)
	}
}

func TestRejectsOutOfBandSecretsAndWidePerms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ops.yaml")
	if err := os.WriteFile(path, []byte("ops_url: http://127.0.0.1:8080\nGITHUB_TOKEN: ghp_nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected Load to reject GITHUB_TOKEN")
	}

	if runtime.GOOS == "windows" {
		return
	}
	if err := os.WriteFile(path, []byte("ops_url: http://127.0.0.1:8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected Load to reject 0644 permissions")
	}
}

func TestCheckWritableRejectsDanglingSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test skipped on windows")
	}
	root := t.TempDir()
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := config.CheckWritable(filepath.Join(dangling, "ops.yaml")); err == nil || !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("CheckWritable dangling err = %v", err)
	}
}
