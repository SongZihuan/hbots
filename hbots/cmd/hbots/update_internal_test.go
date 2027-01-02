package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizeAndCompareVersions(t *testing.T) {
	if got := normalizeUpdateVersion("v0.1.0"); got != "0.1.0" {
		t.Fatalf("normalize v0.1.0 = %q", got)
	}
	if got := normalizeUpdateVersion("0.1.0"); got != "0.1.0" {
		t.Fatalf("normalize 0.1.0 = %q", got)
	}
	if !updateVersionsEqual("v0.4.1", "0.4.1") {
		t.Fatal("v0.4.1 should equal 0.4.1")
	}
	if updateVersionsEqual("0.4.0", "0.4.1") {
		t.Fatal("0.4.0 should not equal 0.4.1")
	}
	if updateVersionsEqual("0.4.1-rc+abc1234", "0.4.1") {
		t.Fatal("rc build should not equal official 0.4.1")
	}
}

func TestUpdateArchiveName(t *testing.T) {
	cases := []struct {
		tag, goos, goarch, want string
	}{
		{"v0.4.1", "darwin", "arm64", "hbots_0.4.1_darwin_arm64.tar.gz"},
		{"0.4.1", "linux", "amd64", "hbots_0.4.1_linux_amd64.tar.gz"},
		{"v0.4.1", "windows", "amd64", "hbots_0.4.1_windows_amd64.zip"},
		{"rc", "linux", "arm64", "hbots_rc_linux_arm64.tar.gz"},
		{"rc", "windows", "arm64", "hbots_rc_windows_arm64.zip"},
	}
	for _, tc := range cases {
		got, err := updateArchiveName(tc.tag, tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("archive %s %s/%s: %v", tc.tag, tc.goos, tc.goarch, err)
		}
		if got != tc.want {
			t.Errorf("archive %s %s/%s = %q, want %q", tc.tag, tc.goos, tc.goarch, got, tc.want)
		}
	}
}

func TestProcessFlagParsing(t *testing.T) {
	args := []string{"hbots", "server", "start", "--foreground", "--home", "/tmp/srv", "--config", "/tmp/custom.yaml"}
	if got := processFlag(args, "--home"); got != "/tmp/srv" {
		t.Fatalf("home = %q", got)
	}
	if got := processFlag(args, "--config"); got != "/tmp/custom.yaml" {
		t.Fatalf("config = %q", got)
	}
	if !hasProcessFlag([]string{"--token", "secret"}, "--token") {
		t.Fatal("expected --token to be detected")
	}
}

func TestEnvValueFoldMatchesWindowsCase(t *testing.T) {
	env := map[string]string{"hbots_token": "secret"}
	if got := envValueFold(env, "HBOTS_TOKEN"); got != "secret" {
		t.Fatalf("folded token = %q", got)
	}
}

func TestLaunchdPIDMatchIsExact(t *testing.T) {
	out := "gui/501/com.hbots.client.daemon = {\n\tpid = 1234\n}\n"
	if !launchdOutputHasPID(out, 1234) {
		t.Fatal("expected exact pid match")
	}
	if launchdOutputHasPID(out, 123) || launchdOutputHasPID(out, 234) {
		t.Fatal("substring pid must not match")
	}
}

func TestServiceQueryCouldNotFindIsUnmanaged(t *testing.T) {
	if !serviceQueryMeansUnmanaged(fmt.Errorf("Could not find service")) {
		t.Fatal("macOS stopped/missing service should be treated as unmanaged")
	}
}

func TestUpdateCheckDoesNotReplace(t *testing.T) {
	env := newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	before, err := os.ReadFile(env.exe)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executeInternal(t, "update", "--check")
	if err != nil {
		t.Fatalf("update --check: %v\n%s", err, out)
	}
	if !strings.Contains(out, "0.4.0") || !strings.Contains(out, "0.4.1") {
		t.Fatalf("check output missing versions:\n%s", out)
	}
	after, err := os.ReadFile(env.exe)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("--check replaced the executable")
	}
	if env.archiveHits != 0 {
		t.Fatalf("--check downloaded archive %d times", env.archiveHits)
	}
}

func TestUpdateChecksumFailureDoesNotReplace(t *testing.T) {
	env := newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	env.badChecksum = true
	env.rebuild(t)
	before, err := os.ReadFile(env.exe)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executeInternal(t, "update", "--version", "0.4.1")
	if err == nil {
		t.Fatalf("expected checksum failure, output:\n%s", out)
	}
	if !strings.Contains(err.Error(), "SHA256 校验失败") {
		t.Fatalf("expected SHA256 checksum failure, got %v\n%s", err, out)
	}
	after, err := os.ReadFile(env.exe)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("checksum failure replaced the executable")
	}
}

func TestUpdateReplacesExecutable(t *testing.T) {
	env := newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	out, err := executeInternal(t, "update", "--version", "v0.4.1")
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	got, err := os.ReadFile(env.exe)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, env.newBin) {
		t.Fatalf("executable was not replaced with archive payload")
	}
}

func executeInternal(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

type updateTestEnv struct {
	exe         string
	newBin      []byte
	archiveHits int
	badChecksum bool
	server      *httptest.Server
	tag         string
}

func newUpdateTestEnv(t *testing.T, current, latestTag string) *updateTestEnv {
	t.Helper()
	dir := t.TempDir()
	exeName := "hbots"
	if runtime.GOOS == "windows" {
		exeName = "hbots.exe"
	}
	exe := filepath.Join(dir, exeName)
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := &updateTestEnv{exe: exe, newBin: []byte("new-binary-payload"), tag: latestTag}
	origVersion := version
	origExe := updateExecutable
	origAPI := updateAPIBase
	origDL := updateDownloadBase
	origGOOS, origGOARCH := updateGOOS, updateGOARCH
	origProbeS, origProbeD := updateProbeServer, updateProbeDaemon
	origHome, origSock, origState := updateServerHome, updateDaemonSocket, updateDaemonState
	env.rebuild(t)
	version = current
	updateExecutable = func() (string, error) { return exe, nil }
	updateGOOS, updateGOARCH = runtime.GOOS, runtime.GOARCH
	updateProbeServer = func() (bool, error) { return false, nil }
	updateProbeDaemon = func() (bool, error) { return false, nil }
	t.Cleanup(func() {
		version = origVersion
		updateExecutable = origExe
		updateAPIBase = origAPI
		updateDownloadBase = origDL
		updateGOOS, updateGOARCH = origGOOS, origGOARCH
		updateProbeServer, updateProbeDaemon = origProbeS, origProbeD
		updateServerHome, updateDaemonSocket, updateDaemonState = origHome, origSock, origState
		env.server.Close()
	})
	return env
}

func (e *updateTestEnv) rebuild(t *testing.T) {
	t.Helper()
	if e.server != nil {
		e.server.Close()
	}
	archiveName, err := updateArchiveName(e.tag, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes := packUpdateArchive(t, e.newBin)
	sum := sha256.Sum256(archiveBytes)
	checksum := hex.EncodeToString(sum[:])
	if e.badChecksum {
		checksum = strings.Repeat("a", 64)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/SongZihuan/hbots/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": e.tag})
	})
	mux.HandleFunc("/repos/SongZihuan/hbots/releases/tags/"+e.tag, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": e.tag})
	})
	mux.HandleFunc("/"+e.tag+"/"+archiveName, func(w http.ResponseWriter, _ *http.Request) {
		e.archiveHits++
		_, _ = w.Write(archiveBytes)
	})
	mux.HandleFunc("/"+e.tag+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  %s\n", checksum, archiveName)
	})
	e.server = httptest.NewServer(mux)
	updateAPIBase = e.server.URL
	updateDownloadBase = e.server.URL
}

func packUpdateArchive(t *testing.T, payload []byte) []byte {
	t.Helper()
	name := "hbots"
	if runtime.GOOS == "windows" {
		name = "hbots.exe"
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(payload))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
