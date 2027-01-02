package main_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

type doctorTestEnv struct {
	home, config, opsConfig, socket, state string
}

func newDoctorTestEnv(t *testing.T) doctorTestEnv {
	t.Helper()
	t.Setenv("HBOTS_URL", "")
	t.Setenv("HBOTS_OPS_URL", "")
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

func startDoctorIPC(t *testing.T, socketPath string, status any) {
	t.Helper()
	srv, err := localipc.Listen(localipc.Options{
		SocketPath: socketPath,
		StatusFunc: func() any { return status },
	})
	if err != nil {
		t.Fatal(err)
	}
	serveErr := srv.Start()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("close doctor IPC: %v", err)
		}
		if err := <-serveErr; err != nil {
			t.Errorf("serve doctor IPC: %v", err)
		}
	})
}

func doctorCLIVersion(t *testing.T) string {
	t.Helper()
	out, err := execute(t, "version")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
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

func TestDoctorVersionMismatchFailsWithRestartHint(t *testing.T) {
	env := newDoctorTestEnv(t)
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(health.Close)
	startDoctorIPC(t, app.SocketPath(env.home), app.Status{
		OK:      true,
		State:   "running",
		Version: "0.0.1-old",
		Addr:    strings.TrimPrefix(health.URL, "http://"),
	})
	startDoctorIPC(t, env.socket, daemon.ServiceStatus{OK: true, State: "running", Version: "0.0.1-old"})

	out, err := execute(t, env.args()...)
	if err == nil {
		t.Fatalf("expected non-zero exit on version mismatch:\n%s", out)
	}
	mustExitCode(t, err, ExitError)
	for _, want := range []string{"0.0.1-old", "hbots server start", "hbots client daemon stop"} {
		if !strings.Contains(out, want) {
			t.Errorf("mismatch output missing %q:\n%s", want, out)
		}
	}
}

func TestDoctorLocalHealthzSuccessAndFailure(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		env := newDoctorTestEnv(t)
		health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}))
		t.Cleanup(health.Close)
		startDoctorIPC(t, app.SocketPath(env.home), app.Status{
			OK:      true,
			State:   "running",
			Version: doctorCLIVersion(t),
			Addr:    strings.TrimPrefix(health.URL, "http://"),
		})

		out, err := execute(t, env.args()...)
		if err != nil {
			t.Fatalf("local healthz ok: %v\n%s", err, out)
		}
		if !strings.Contains(out, "/healthz") {
			t.Fatalf("expected local healthz mention:\n%s", out)
		}
	})

	t.Run("failure", func(t *testing.T) {
		env := newDoctorTestEnv(t)
		health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(health.Close)
		startDoctorIPC(t, app.SocketPath(env.home), app.Status{
			OK:      true,
			State:   "running",
			Version: doctorCLIVersion(t),
			Addr:    strings.TrimPrefix(health.URL, "http://"),
		})

		out, err := execute(t, env.args()...)
		if err == nil {
			t.Fatalf("expected local healthz failure:\n%s", out)
		}
		mustExitCode(t, err, ExitError)
		if !strings.Contains(out, "/healthz") || !strings.Contains(out, "503") {
			t.Fatalf("health failure output:\n%s", out)
		}
	})
}

func TestDoctorPermissionOKAndTooOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	env := newDoctorTestEnv(t)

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

func TestDoctorJSONOutput(t *testing.T) {
	env := newDoctorTestEnv(t)
	out, err := execute(t, env.args("--json")...)
	if err != nil {
		t.Fatalf("doctor --json: %v\n%s", err, out)
	}
	var report struct {
		OK         bool   `json:"ok"`
		CLIVersion string `json:"cli_version"`
		Fail       int    `json:"fail"`
		Checks     []struct {
			ID      string `json:"id"`
			Status  string `json:"status"`
			Summary string `json:"summary"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &report); err != nil {
		t.Fatalf("json decode: %v\n%s", err, out)
	}
	versionOut, err := execute(t, "version")
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK || report.Fail != 0 || report.CLIVersion != strings.TrimSpace(versionOut) || len(report.Checks) == 0 {
		t.Fatalf("unexpected json report: %+v", report)
	}
	for _, check := range report.Checks {
		if check.ID == "" || check.Summary == "" {
			t.Fatalf("check missing id/summary: %+v", check)
		}
		switch check.Status {
		case "pass", "warn", "fail", "skip":
		default:
			t.Fatalf("check has invalid status: %+v", check)
		}
	}
}

func TestDoctorCustomConfigParentPermNotRequired(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	env := newDoctorTestEnv(t)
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

func TestDoctorUnconfiguredRemoteSkipsHealthcheck(t *testing.T) {
	env := newDoctorTestEnv(t)
	out, err := execute(t, env.args()...)
	if err != nil {
		t.Fatalf("unconfigured remote: %v\n%s", err, out)
	}
	if !strings.Contains(out, "未配置") {
		t.Fatalf("expected unconfigured remote skip:\n%s", out)
	}
}
