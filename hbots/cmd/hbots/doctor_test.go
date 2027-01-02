package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

type doctorTestEnv struct {
	home, config, opsConfig, socket, state string
}

func newDoctorTestEnv(t *testing.T) doctorTestEnv {
	t.Helper()
	root := t.TempDir()
	env := doctorTestEnv{
		home:      filepath.Join(root, "server"),
		config:    filepath.Join(root, "config.yaml"),
		opsConfig: filepath.Join(root, "ops.yaml"),
		socket:    filepath.Join(root, "daemon.sock"),
		state:     filepath.Join(root, "daemon-state.json"),
	}
	if err := os.MkdirAll(env.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(env.home, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.home, "config.yaml"), []byte("workspace: .\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.home, "keys", "auth.sign"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.config, []byte("profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func (e doctorTestEnv) args(extra ...string) []string {
	args := []string{"doctor", "--home", e.home, "--config", e.config, "--ops-config", e.opsConfig, "--socket", e.socket, "--state-file", e.state}
	return append(args, extra...)
}

func stubDoctorProbes(t *testing.T, server app.Status, serverErr error, dmn daemon.ServiceStatus, daemonErr error) {
	t.Helper()
	origS, origD := doctorProbeServer, doctorProbeDaemon
	doctorProbeServer = func(context.Context, string) (app.Status, error) { return server, serverErr }
	doctorProbeDaemon = func(context.Context, string, string, string) (daemon.ServiceStatus, error) {
		return dmn, daemonErr
	}
	t.Cleanup(func() {
		doctorProbeServer, doctorProbeDaemon = origS, origD
	})
}

type doctorRoundTrip func(*http.Request) (*http.Response, error)

func (f doctorRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func stubDoctorPATH(t *testing.T) {
	t.Helper()
	origLook, origExe := doctorLookPath, doctorExecutable
	doctorExecutable = func() (string, error) { return "/opt/hbots/bin/hbots", nil }
	doctorLookPath = func(string) (string, error) { return "/opt/hbots/bin/hbots", nil }
	t.Cleanup(func() {
		doctorLookPath, doctorExecutable = origLook, origExe
	})
}

func TestDoctorHelpListed(t *testing.T) {
	out, err := execute(t, "--help")
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	if !strings.Contains(out, "doctor") {
		t.Fatalf("--help missing doctor:\n%s", out)
	}
	help, err := execute(t, "doctor", "--help")
	if err != nil {
		t.Fatalf("doctor --help: %v", err)
	}
	for _, want := range []string{"--json", "--home", "--config", "--socket", "--state-file", "pass", "warn", "fail"} {
		if !strings.Contains(help, want) {
			t.Errorf("doctor --help missing %q:\n%s", want, help)
		}
	}
}

func TestDoctorVersionMatchPasses(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	stubDoctorProbes(t,
		app.Status{OK: true, State: "running", Version: version, Addr: strings.TrimPrefix(srv.URL, "http://")},
		nil,
		daemon.ServiceStatus{OK: true, State: "running", Version: version},
		nil,
	)
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "版本一致") && !strings.Contains(out, version) {
		t.Fatalf("expected version match output:\n%s", out)
	}
	if strings.Contains(out, "[FAIL]") {
		t.Fatalf("unexpected fail:\n%s", out)
	}
}

func TestDoctorVersionMismatchFailsWithRestartHint(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t,
		app.Status{OK: true, State: "running", Version: "0.0.1-old", Addr: "127.0.0.1:1"},
		nil,
		daemon.ServiceStatus{OK: true, State: "running", Version: "0.0.1-old"},
		nil,
	)
	origSvc := updateServerServiceState
	updateServerServiceState = func(string) (string, error) { return "stopped", nil }
	t.Cleanup(func() { updateServerServiceState = origSvc })
	out, err := execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected non-zero exit on version mismatch:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	if !strings.Contains(out, "0.0.1-old") || !strings.Contains(out, "hbots server start") || !strings.Contains(out, "hbots client daemon stop") {
		t.Fatalf("mismatch output missing versions or restart commands:\n%s", out)
	}
}

func TestDoctorNotRunningIsWarnNotFail(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t,
		app.Status{State: "stopped", Home: env.home},
		nil,
		daemon.ServiceStatus{State: "stopped"},
		nil,
	)
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("not running should be warn, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "未运行") {
		t.Fatalf("expected 未运行:\n%s", out)
	}
	if strings.Contains(out, "探测失败") {
		t.Fatalf("stopped must not be reported as probe failure:\n%s", out)
	}
}

func TestDoctorProbeErrorFailsAndIsNotTreatedAsStopped(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{}, errors.New("socket boom"), daemon.ServiceStatus{}, errors.New("daemon boom"))
	out, err := execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected probe error to fail:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	if !strings.Contains(out, "探测失败") || !strings.Contains(out, "未视为未运行") {
		t.Fatalf("probe error output:\n%s", out)
	}
}

func TestDoctorPermissionOKAndTooOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)

	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("compliant perms: %v\n%s", err, out)
	}

	if err := os.Chmod(env.config, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected fail for 0644 config:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	if !strings.Contains(out, "0600") && !strings.Contains(out, "权限") {
		t.Fatalf("permission failure output:\n%s", out)
	}
}

func TestDoctorWindowsSkipsPOSIXPerms(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	orig := doctorGOOS
	doctorGOOS = "windows"
	t.Cleanup(func() { doctorGOOS = orig })
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("windows skip should not fail: %v\n%s", err, out)
	}
	if !strings.Contains(strings.ToLower(out), "skip") && !strings.Contains(out, "跳过") {
		t.Fatalf("expected windows POSIX skip:\n%s", out)
	}
}

func TestDoctorLocalHealthzSuccessAndFailure(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(okSrv.Close)
	stubDoctorProbes(t,
		app.Status{OK: true, State: "running", Version: version, Addr: strings.TrimPrefix(okSrv.URL, "http://")},
		nil,
		daemon.ServiceStatus{State: "stopped"},
		nil,
	)
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("local healthz ok: %v\n%s", err, out)
	}
	if !strings.Contains(out, "/healthz") {
		t.Fatalf("expected local healthz mention:\n%s", out)
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(badSrv.Close)
	stubDoctorProbes(t,
		app.Status{OK: true, State: "running", Version: version, Addr: strings.TrimPrefix(badSrv.URL, "http://")},
		nil,
		daemon.ServiceStatus{State: "stopped"},
		nil,
	)
	out, err = execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected local healthz failure:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
}

func TestDoctorRemoteHealthzSuccessFailureAndUnconfigured(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)

	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("unconfigured remote: %v\n%s", err, out)
	}
	if !strings.Contains(out, "未配置") {
		t.Fatalf("expected unconfigured remote skip:\n%s", out)
	}

	if err := os.WriteFile(env.config, []byte("gateway_url: http://hbots.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origClient := doctorHTTPClient
	doctorHTTPClient = &http.Client{Transport: doctorRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "hbots.example.test" && r.URL.Path == "/healthz" {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`)), Header: make(http.Header), Request: r}, nil
		}
		return nil, fmt.Errorf("unexpected healthz %s", r.URL)
	})}
	t.Cleanup(func() { doctorHTTPClient = origClient })
	out, err = execute(t, env.args()...)
	if err != nil {
		t.Fatalf("remote healthz ok: %v\n%s", err, out)
	}

	doctorHTTPClient = origClient
	if err := os.WriteFile(env.config, []byte("gateway_url: http://203.0.113.1:9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected configured remote unreachable to fail:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	if !strings.Contains(out, "203.0.113.1") {
		t.Fatalf("remote failure should name the configured URL:\n%s", out)
	}
}

func TestDoctorJSONOutput(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t,
		app.Status{OK: true, State: "running", Version: "0.0.1-old", Addr: "127.0.0.1:1"},
		nil,
		daemon.ServiceStatus{State: "stopped"},
		nil,
	)
	out, err := execute(t, env.args("--json")...)
	if err == nil {
		t.Fatalf("json mismatch should fail:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	var report doctorReport
	if jerr := json.Unmarshal([]byte(strings.TrimSpace(out)), &report); jerr != nil {
		t.Fatalf("json decode: %v\n%s", jerr, out)
	}
	if report.OK || report.CLIVersion != version || len(report.Checks) == 0 {
		t.Fatalf("unexpected json report: %+v", report)
	}
	foundFail := false
	for _, c := range report.Checks {
		if c.Status == "fail" {
			foundFail = true
		}
		if c.ID == "" || c.Summary == "" {
			t.Fatalf("check missing id/summary: %+v", c)
		}
	}
	if !foundFail {
		t.Fatalf("json report missing fail check: %+v", report)
	}
}

func TestDoctorCustomConfigParentPermNotRequired(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	if err := os.Chmod(filepath.Dir(env.config), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("custom --config parent 0755 should pass: %v\n%s", err, out)
	}
}

func TestDoctorInvalidConfigFails(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	if err := os.WriteFile(env.config, []byte("gateway_url: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, env.args()...)
	if err == nil {
		t.Fatalf("invalid config should fail:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	if !strings.Contains(out, "无法读取或解析") {
		t.Fatalf("invalid config output:\n%s", out)
	}
}

func TestDoctorEnvURLOverride(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	t.Setenv("HBOTS_URL", "http://hbots.example.test")
	origClient := doctorHTTPClient
	doctorHTTPClient = &http.Client{Transport: doctorRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "hbots.example.test" && r.URL.Path == "/healthz" {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`)), Header: make(http.Header), Request: r}, nil
		}
		return nil, fmt.Errorf("unexpected %s", r.URL)
	})}
	t.Cleanup(func() { doctorHTTPClient = origClient })
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("env remote healthz: %v\n%s", err, out)
	}
	if !strings.Contains(out, "hbots.example.test") {
		t.Fatalf("expected env URL to be checked:\n%s", out)
	}
}

func TestDoctorIsolatedOpsURLDoesNotRequireHealthz(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	if err := os.WriteFile(env.config, []byte("gateway_url: http://gw.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.opsConfig, []byte("ops_url: http://ops.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origClient := doctorHTTPClient
	doctorHTTPClient = &http.Client{Transport: doctorRoundTrip(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Host == "gw.example.test" && r.URL.Path == "/healthz":
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok"}`)), Header: make(http.Header), Request: r}, nil
		case r.URL.Host == "ops.example.test" && r.URL.Path == "/v1/ops/status":
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`)), Header: make(http.Header), Request: r}, nil
		case r.URL.Host == "ops.example.test" && r.URL.Path == "/healthz":
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
		default:
			return nil, fmt.Errorf("unexpected %s", r.URL)
		}
	})}
	t.Cleanup(func() { doctorHTTPClient = origClient })
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("isolated ops should not require /healthz: %v\n%s", err, out)
	}
}

func TestDoctorRestartHintUsesSupervisedService(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t,
		app.Status{OK: true, State: "running", Version: "0.0.1-old", Addr: "127.0.0.1:1"},
		nil,
		daemon.ServiceStatus{State: "stopped"},
		nil,
	)
	orig := updateServerServiceState
	updateServerServiceState = func(string) (string, error) { return "running", nil }
	t.Cleanup(func() { updateServerServiceState = orig })
	out, err := execute(t, "doctor", "--config", env.config, "--socket", env.socket, "--state-file", env.state)
	if err == nil {
		t.Fatalf("expected version mismatch:\n%s", out)
	}
	if !strings.Contains(out, "hbots server service stop") {
		t.Fatalf("supervised server should hint service restart:\n%s", out)
	}
}

func TestDoctorOpsUsesIndependentOpsConfig(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	if err := os.WriteFile(env.opsConfig, []byte("ops_url: http://ops-only.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HBOTS_URL", "http://127.0.0.1:9")
	origClient := doctorHTTPClient
	doctorHTTPClient = &http.Client{Transport: doctorRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "ops-only.example.test" && r.URL.Path == "/v1/ops/status" {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`)), Header: make(http.Header), Request: r}, nil
		}
		if r.URL.Host == "ops-only.example.test" && r.URL.Path == "/healthz" {
			return nil, fmt.Errorf("ops-only URL should not require /healthz")
		}
		return nil, fmt.Errorf("unexpected %s", r.URL)
	})}
	t.Cleanup(func() { doctorHTTPClient = origClient })
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("ops remote: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ops-only.example.test") {
		t.Fatalf("expected ops URL to be checked:\n%s", out)
	}
}

func TestDoctorWindowsStillRejectsForbiddenConfigKeys(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t, app.Status{State: "stopped"}, nil, daemon.ServiceStatus{State: "stopped"}, nil)
	orig := doctorGOOS
	doctorGOOS = "windows"
	t.Cleanup(func() { doctorGOOS = orig })
	if err := os.WriteFile(env.config, []byte("github_token: leaked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, env.args()...)
	if err == nil {
		t.Fatalf("forbidden config key should fail:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
}

func TestDoctorCustomDaemonHintIgnoresSupervisor(t *testing.T) {
	env := newDoctorTestEnv(t)
	stubDoctorPATH(t)
	stubDoctorProbes(t,
		app.Status{State: "stopped"},
		nil,
		daemon.ServiceStatus{OK: true, State: "running", Version: "0.0.1-old", PID: 42},
		nil,
	)
	orig := updateDaemonSupervisor
	updateDaemonSupervisor = func(int) (bool, error) { return true, nil }
	t.Cleanup(func() { updateDaemonSupervisor = orig })
	out, err := execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected daemon version mismatch:\n%s", out)
	}
	if strings.Contains(out, "systemctl --user restart") || strings.Contains(out, "launchctl kickstart") {
		t.Fatalf("custom --socket daemon should not hint default supervisor restart:\n%s", out)
	}
	if !strings.Contains(out, "--socket "+env.socket) {
		t.Fatalf("expected custom socket restart hint:\n%s", out)
	}
}
