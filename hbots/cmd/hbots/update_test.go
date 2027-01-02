package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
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

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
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

func TestVerifyUpdateChecksum(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "hbots_0.4.1_linux_amd64.tar.gz")
	payload := []byte("archive-bytes")
	if err := os.WriteFile(archive, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	ok := filepath.Join(dir, "checksums.ok")
	if err := os.WriteFile(ok, []byte(hex.EncodeToString(sum[:])+"  hbots_0.4.1_linux_amd64.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUpdateChecksum(ok, "hbots_0.4.1_linux_amd64.tar.gz", archive); err != nil {
		t.Fatalf("expected checksum success: %v", err)
	}
	bad := filepath.Join(dir, "checksums.bad")
	if err := os.WriteFile(bad, []byte(strings.Repeat("0", 64)+"  hbots_0.4.1_linux_amd64.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUpdateChecksum(bad, "hbots_0.4.1_linux_amd64.tar.gz", archive); err == nil {
		t.Fatal("expected checksum failure")
	}
}

func TestUpdateCheckDoesNotReplace(t *testing.T) {
	env := newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	before, err := os.ReadFile(env.exe)
	if err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "update", "--check")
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

func TestUpdateRejectsRCAndVersionTogether(t *testing.T) {
	_ = newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	_, err := execute(t, "update", "--rc", "--version", "v0.4.1")
	if err == nil {
		t.Fatal("expected --rc and --version to conflict")
	}
	if !strings.Contains(err.Error(), "--rc") {
		t.Fatalf("conflict error = %v", err)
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
	out, err := execute(t, "update", "--version", "0.4.1")
	if err == nil {
		t.Fatalf("expected checksum failure, output:\n%s", out)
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
	out, err := execute(t, "update", "--version", "v0.4.1")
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

func TestUpdatePrintsRestartHintsWithoutRestartFlag(t *testing.T) {
	env := newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	updateProbeServer = func() (bool, error) { return true, nil }
	updateProbeDaemon = func() (bool, error) { return true, nil }
	updateServerServiceState = func(string) (string, error) { return "stopped", nil }
	t.Cleanup(func() { updateServerServiceState = localServerServiceState })
	restarted := 0
	updateRestartServer = func(ctx context.Context) error { restarted++; return nil }
	updateRestartDaemon = func(ctx context.Context) error { restarted++; return nil }
	t.Cleanup(func() {
		updateRestartServer = restartLocalServer
		updateRestartDaemon = restartLocalDaemon
	})
	out, err := execute(t, "update", "--version", "0.4.1")
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	if restarted != 0 {
		t.Fatalf("restarted %d processes without --restart", restarted)
	}
	if !strings.Contains(out, "hbots server start") {
		t.Fatalf("missing server restart hint:\n%s", out)
	}
	if !strings.Contains(out, "hbots client daemon stop && hbots client daemon start") {
		t.Fatalf("missing daemon restart hint:\n%s", out)
	}
	_ = env
}

func TestUpdateRestartOnlyRunningProcesses(t *testing.T) {
	_ = newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	updateProbeServer = func() (bool, error) { return true, nil }
	updateProbeDaemon = func() (bool, error) { return false, nil }
	var serverRestarted, daemonRestarted bool
	updateRestartServer = func(ctx context.Context) error { serverRestarted = true; return nil }
	updateRestartDaemon = func(ctx context.Context) error { daemonRestarted = true; return nil }
	t.Cleanup(func() {
		updateRestartServer = restartLocalServer
		updateRestartDaemon = restartLocalDaemon
	})
	out, err := execute(t, "update", "--version", "0.4.1", "--restart")
	if err != nil {
		t.Fatalf("update --restart: %v\n%s", err, out)
	}
	if !serverRestarted || daemonRestarted {
		t.Fatalf("restart flags server=%v daemon=%v", serverRestarted, daemonRestarted)
	}
}

func TestCleanupUpdateBackupsRemovesUnlockedOldFiles(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "hbots")
	if err := os.WriteFile(dest, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := dest + ".old.1-2"
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanupUpdateBackups(dest)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("expected unlocked backup to be removed, err=%v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("current binary should stay: %v", err)
	}
}

func TestUpdateProbeErrorIsNotTreatedAsStopped(t *testing.T) {
	_ = newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	updateProbeServer = func() (bool, error) { return false, fmt.Errorf("status timeout") }
	updateProbeDaemon = func() (bool, error) { return false, nil }
	updateServerServiceState = func(string) (string, error) { return "stopped", nil }
	t.Cleanup(func() { updateServerServiceState = localServerServiceState })
	out, err := execute(t, "update", "--version", "0.4.1")
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	if !strings.Contains(out, "探测 hbots server 失败") || !strings.Contains(out, "未视为未运行") {
		t.Fatalf("missing probe failure warning:\n%s", out)
	}
	if !strings.Contains(out, "hbots server start") {
		t.Fatalf("probe failure should still print restart hint:\n%s", out)
	}
}

func TestUpdatePrintsProbeScopeAndHonorsHomeFlag(t *testing.T) {
	_ = newUpdateTestEnv(t, "0.4.0", "v0.4.1")
	home := filepath.Join(t.TempDir(), "custom-home")
	updateProbeServer = probeLocalServer
	updateProbeDaemon = func() (bool, error) { return false, nil }
	out, err := execute(t, "update", "--version", "0.4.1", "--home", home)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	if !strings.Contains(out, "探测范围：") || !strings.Contains(out, home) {
		t.Fatalf("missing custom probe scope:\n%s", out)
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

func TestRestartLocalServerSkipsWhenArgsUnknown(t *testing.T) {
	home := t.TempDir()
	updateServerHome = home
	t.Cleanup(func() { updateServerHome = "" })
	updateServerServiceState = func(string) (string, error) { return "stopped", nil }
	updateReadProcessArgs = func(int) ([]string, error) { return nil, fmt.Errorf("permission denied") }
	t.Cleanup(func() {
		updateServerServiceState = localServerServiceState
		updateReadProcessArgs = readProcessArgs
	})
	// No running server: Probe reports stopped, restart should fail before spawn.
	err := restartLocalServer(context.Background())
	if err == nil {
		t.Fatal("expected restart to fail or skip without a running server")
	}
}

func TestRestartLocalServerUsesServiceManager(t *testing.T) {
	home := t.TempDir()
	updateServerHome = home
	t.Cleanup(func() { updateServerHome = "" })
	origProbe := updateServerProbe
	updateServerProbe = func(context.Context, string) (app.Status, error) {
		return app.Status{State: "running", PID: 42, Home: home}, nil
	}
	var actions []string
	updateServerServiceState = func(string) (string, error) { return "running", nil }
	origMatch := updateServerServiceMatch
	updateServerServiceMatch = func(st app.Status) (bool, error) { return st.PID == 42, nil }
	origCmd := updateServerServiceCmd
	updateServerServiceCmd = func(_, _, action string) (string, error) {
		actions = append(actions, action)
		return "", nil
	}
	t.Cleanup(func() {
		updateServerProbe = origProbe
		updateServerServiceState = localServerServiceState
		updateServerServiceMatch = origMatch
		updateServerServiceCmd = origCmd
	})
	if err := restartLocalServer(context.Background()); err != nil {
		t.Fatalf("supervised restart: %v", err)
	}
	if len(actions) != 2 || actions[0] != "stop" || actions[1] != "start" {
		t.Fatalf("service actions = %v", actions)
	}
}

func TestRestartLocalServerIgnoresUnrelatedService(t *testing.T) {
	home := t.TempDir()
	updateServerHome = home
	t.Cleanup(func() { updateServerHome = "" })
	origProbe := updateServerProbe
	updateServerProbe = func(context.Context, string) (app.Status, error) {
		return app.Status{State: "running", PID: 7, Home: home}, nil
	}
	updateServerServiceState = func(string) (string, error) { return "running", nil }
	origMatch := updateServerServiceMatch
	updateServerServiceMatch = func(app.Status) (bool, error) { return false, nil }
	called := false
	origCmd := updateServerServiceCmd
	updateServerServiceCmd = func(_, _, action string) (string, error) {
		called = true
		return "", nil
	}
	origArgs := updateReadProcessArgs
	updateReadProcessArgs = func(int) ([]string, error) {
		return []string{"hbots", "server", "start", "--home", home, "--config", filepath.Join(home, "custom.yaml")}, nil
	}
	t.Cleanup(func() {
		updateServerProbe = origProbe
		updateServerServiceState = localServerServiceState
		updateServerServiceMatch = origMatch
		updateServerServiceCmd = origCmd
		updateReadProcessArgs = origArgs
	})
	err := restartLocalServer(context.Background())
	if called {
		t.Fatal("unrelated service should not be restarted")
	}
	if err == nil {
		t.Fatal("expected halt/spawn against missing custom server to fail")
	}
}

func TestRestartLocalDaemonSkipsWhenTokenFlagPresent(t *testing.T) {
	origProbe := updateDaemonProbe
	updateDaemonProbe = func(context.Context, string, string, string) (daemon.ServiceStatus, error) {
		return daemon.ServiceStatus{State: "running", PID: 9}, nil
	}
	updateDaemonSupervisor = func(int) (bool, error) { return false, nil }
	updateReadProcessArgs = func(int) ([]string, error) {
		return []string{"hbots", "client", "daemon", "start", "--foreground", "--token", "secret"}, nil
	}
	t.Cleanup(func() {
		updateDaemonProbe = origProbe
		updateDaemonSupervisor = localDaemonSupervisor
		updateReadProcessArgs = readProcessArgs
	})
	err := restartLocalDaemon(context.Background())
	if err == nil || !strings.Contains(err.Error(), "--token") {
		t.Fatalf("expected token skip, got %v", err)
	}
}

func TestRestartLocalDaemonSkipsWhenEnvTokenPresent(t *testing.T) {
	origProbe := updateDaemonProbe
	updateDaemonProbe = func(context.Context, string, string, string) (daemon.ServiceStatus, error) {
		return daemon.ServiceStatus{State: "running", PID: 11}, nil
	}
	updateDaemonSupervisor = func(int) (bool, error) { return false, nil }
	updateReadProcessArgs = func(int) ([]string, error) {
		return []string{"hbots", "client", "daemon", "start", "--foreground"}, nil
	}
	updateReadProcessEnv = func(int) (map[string]string, error) {
		return map[string]string{"HBOTS_TOKEN": "secret"}, nil
	}
	t.Cleanup(func() {
		updateDaemonProbe = origProbe
		updateDaemonSupervisor = localDaemonSupervisor
		updateReadProcessArgs = readProcessArgs
		updateReadProcessEnv = readProcessEnv
	})
	err := restartLocalDaemon(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Token") {
		t.Fatalf("expected env token skip, got %v", err)
	}
}

func TestRestartLocalDaemonUsesSupervisor(t *testing.T) {
	origProbe := updateDaemonProbe
	updateDaemonProbe = func(context.Context, string, string, string) (daemon.ServiceStatus, error) {
		return daemon.ServiceStatus{State: "running", PID: 15}, nil
	}
	updateDaemonSupervisor = func(pid int) (bool, error) { return pid == 15, nil }
	called := false
	updateRestartSupervisor = func(context.Context) error { called = true; return nil }
	t.Cleanup(func() {
		updateDaemonProbe = origProbe
		updateDaemonSupervisor = localDaemonSupervisor
		updateRestartSupervisor = restartSupervisedDaemon
	})
	if err := restartLocalDaemon(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("expected supervised daemon restart")
	}
}

func TestRestartLocalDaemonSkipsWhenSupervisorQueryFails(t *testing.T) {
	origProbe := updateDaemonProbe
	updateDaemonProbe = func(context.Context, string, string, string) (daemon.ServiceStatus, error) {
		return daemon.ServiceStatus{State: "running", PID: 21}, nil
	}
	updateDaemonSupervisor = func(int) (bool, error) { return false, fmt.Errorf("user bus unavailable") }
	called := false
	updateRestartSupervisor = func(context.Context) error { called = true; return nil }
	t.Cleanup(func() {
		updateDaemonProbe = origProbe
		updateDaemonSupervisor = localDaemonSupervisor
		updateRestartSupervisor = restartSupervisedDaemon
	})
	err := restartLocalDaemon(context.Background())
	if called {
		t.Fatal("supervisor restart should not run after query failure")
	}
	if err == nil || !strings.Contains(err.Error(), "监管") {
		t.Fatalf("expected supervisor query skip, got %v", err)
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

func TestRestartLocalDaemonSkipsWhenUpdaterHasToken(t *testing.T) {
	t.Setenv("HBOTS_TOKEN", "updater-token")
	origProbe := updateDaemonProbe
	updateDaemonProbe = func(context.Context, string, string, string) (daemon.ServiceStatus, error) {
		return daemon.ServiceStatus{State: "running", PID: 31}, nil
	}
	updateDaemonSupervisor = func(int) (bool, error) { return false, nil }
	updateReadProcessArgs = func(int) ([]string, error) {
		return []string{"hbots", "client", "daemon", "start", "--foreground"}, nil
	}
	updateReadProcessEnv = func(int) (map[string]string, error) { return map[string]string{}, nil }
	t.Cleanup(func() {
		updateDaemonProbe = origProbe
		updateDaemonSupervisor = localDaemonSupervisor
		updateReadProcessArgs = readProcessArgs
		updateReadProcessEnv = readProcessEnv
	})
	err := restartLocalDaemon(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Token") {
		t.Fatalf("expected updater token skip, got %v", err)
	}
}

func TestReadProcessArgsSelf(t *testing.T) {
	args, err := readProcessArgs(os.Getpid())
	if err != nil {
		t.Fatalf("read self args: %v", err)
	}
	if len(args) == 0 {
		t.Fatal("expected process args")
	}
}

func TestUpdateHelpAndRootListing(t *testing.T) {
	out, err := execute(t, "update", "--help")
	if err != nil {
		t.Fatalf("update --help: %v", err)
	}
	for _, want := range []string{"--check", "--rc", "--version", "--restart", "--home", "--socket", "--state-file"} {
		if !strings.Contains(out, want) {
			t.Errorf("update --help missing %q:\n%s", want, out)
		}
	}
	root, err := execute(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(root, "update") {
		t.Fatalf("root help missing update:\n%s", root)
	}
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
	env.rebuild(t)

	origVersion := version
	origExe := updateExecutable
	origAPI := updateAPIBase
	origDL := updateDownloadBase
	origGOOS, origGOARCH := updateGOOS, updateGOARCH
	origProbeS, origProbeD := updateProbeServer, updateProbeDaemon
	origHome, origSock, origState := updateServerHome, updateDaemonSocket, updateDaemonState
	version = current
	updateExecutable = func() (string, error) { return exe, nil }
	updateAPIBase = env.server.URL
	updateDownloadBase = env.server.URL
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
