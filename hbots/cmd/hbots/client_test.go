package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

const testClientToken = "bg_user_secret_token_do_not_leak"

type jsonEnvelopeResp struct {
	OK       bool            `json:"ok"`
	Command  string          `json:"command"`
	ExitCode int             `json:"exit_code"`
	Data     json.RawMessage `json:"data"`
	Error    *struct {
		Code       string `json:"code"`
		Message    string `json:"message"`
		HTTPStatus int    `json:"http_status"`
		Detail     string `json:"detail"`
	} `json:"error"`
}

func clearClientEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HBOTS_CONFIG", filepath.Join(t.TempDir(), "isolated-config.yaml"))
	t.Setenv("HBOTS_URL", "")
	t.Setenv("HBOTS_TOKEN", "")
	t.Setenv("BOTGATE_URL", "")
	t.Setenv("BOTGATE_TOKEN", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")
}

func mustExitCode(t *testing.T, err error, want int) {
	t.Helper()
	if want == ExitOK {
		if err != nil {
			t.Fatalf("expected exit 0, got err=%v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("expected error with exit code %d, got nil", want)
	}
	var ec interface{ ExitCode() int }
	if !errors.As(err, &ec) {
		t.Fatalf("error %T (%v) does not implement ExitCode()", err, err)
	}
	if ec.ExitCode() != want {
		t.Fatalf("ExitCode() = %d, want %d (err=%v)", ec.ExitCode(), want, err)
	}
}

func decodeEnvelope(t *testing.T, raw string) jsonEnvelopeResp {
	t.Helper()
	var env jsonEnvelopeResp
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &env); err != nil {
		t.Fatalf("output is not valid JSON: %v\nraw:\n%s", err, raw)
	}
	return env
}

func TestClientEndToEndWithRealServer(t *testing.T) {
	clearClientEnv(t)
	srv := startRemoteOpsServer(t, true)

	// Prepare shared ~/.hbots/config.yaml with admin ops credentials first.
	clientDir := filepath.Join(t.TempDir(), ".hbots")
	cfgPath := filepath.Join(clientDir, "config.yaml")
	issuedPair, err := srv.pair.Issue(gateway.PairIssueRequest{})
	if err != nil {
		t.Fatalf("pair.Issue: %v", err)
	}
	if out, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, "--name", "rootadmin", issuedPair.Code); err != nil {
		t.Fatalf("ops pair: %v\n%s", err, out)
	}

	// Push an ordinary user command pipeline & an admin-only query pipeline via ops.
	cmdPipe := `pipeline(name = "demo.note", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    me = env.auth.me(token = ctx.secret("runner", "token"))
    return {"actor": me["name"], "note": inputs.get("note", "")}
`
	if out, err := executeIn(t, cmdPipe, "ops", "pipeline", "push", "--config", cfgPath, "--name", "demo.note"); err != nil {
		t.Fatalf("push demo.note: %v\n%s", err, out)
	}
	adminOnlyPipe := `pipeline(name = "admin.secret_info", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    me = env.auth.me(token = ctx.secret("runner", "token"))
    return "admin" in me["roles"]
def run(ctx, inputs, env):
    return {"secret": "ok"}
`
	if out, err := executeIn(t, adminOnlyPipe, "ops", "pipeline", "push", "--config", cfgPath, "--name", "admin.secret_info"); err != nil {
		t.Fatalf("push admin.secret_info: %v\n%s", err, out)
	}

	// Create ordinary non-admin user bob and issue a token.
	createdOut, err := execute(t, "ops", "auth", "user", "create", "--config", cfgPath, "--name", "bob", "--role", "user")
	if err != nil {
		t.Fatalf("create bob: %v\n%s", err, createdOut)
	}
	bobID := fieldValue(t, createdOut, "id=")
	issueOut, err := execute(t, "ops", "auth", "user", "issue-token", "--config", cfgPath, bobID)
	if err != nil {
		t.Fatalf("issue bob token: %v\n%s", err, issueOut)
	}
	bobToken := extractPlainToken(t, issueOut)
	bobTokID := fieldValue(t, issueOut, "id=")

	// 1. Login as ordinary user via stdin (verifying non-leak, 0600, and preservation of ops fields).
	loginOut, err := executeIn(t, bobToken+"\n", "client", "login", "--config", cfgPath, "--url", srv.execBase, "--json")
	mustExitCode(t, err, ExitOK)
	if strings.Contains(loginOut, bobToken) {
		t.Fatalf("login output leaked token:\n%s", loginOut)
	}
	loginEnv := decodeEnvelope(t, loginOut)
	if !loginEnv.OK || loginEnv.Command != "login" || loginEnv.ExitCode != ExitOK {
		t.Fatalf("unexpected login envelope: %+v", loginEnv)
	}
	if finfo, err := os.Stat(cfgPath); err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("config perm = %v err=%v, want 0600", finfo, err)
	}
	if dinfo, err := os.Stat(clientDir); err != nil || dinfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %v err=%v, want 0700", dinfo, err)
	}
	savedCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if savedCfg.GatewayURL != srv.execBase || savedCfg.AccessToken != bobToken {
		t.Fatalf("saved client fields invalid: %+v", savedCfg)
	}
	if savedCfg.OpsURL != srv.opsBase || savedCfg.OpsToken == "" {
		t.Fatalf("ops fields overwritten by client login: %+v", savedCfg)
	}

	// 2. Health check (text and --json) using saved config.
	healthText, err := execute(t, "client", "health", "--config", cfgPath)
	mustExitCode(t, err, ExitOK)
	if !strings.Contains(healthText, "status=ok") {
		t.Fatalf("health text = %q", healthText)
	}
	healthJSON, err := execute(t, "client", "health", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitOK)
	healthEnv := decodeEnvelope(t, healthJSON)
	if !healthEnv.OK || healthEnv.Command != "health" || healthEnv.ExitCode != ExitOK {
		t.Fatalf("unexpected health envelope: %+v", healthEnv)
	}
	var healthData struct {
		ServerURL  string `json:"server_url"`
		HTTPStatus int    `json:"http_status"`
		Status     string `json:"status"`
	}
	if err := json.Unmarshal(healthEnv.Data, &healthData); err != nil || healthData.Status != "ok" || healthData.HTTPStatus != 200 || healthData.ServerURL != srv.execBase {
		t.Fatalf("unexpected health data: %+v err=%v", healthData, err)
	}

	// 3. Query auth.me with ordinary user token from saved config (--json and text).
	queryJSON, err := execute(t, "client", "query", "auth.me", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitOK)
	queryEnv := decodeEnvelope(t, queryJSON)
	if !queryEnv.OK || queryEnv.Command != "query" || queryEnv.ExitCode != ExitOK {
		t.Fatalf("unexpected query envelope: %+v", queryEnv)
	}
	var queryData struct {
		Pipeline   string         `json:"pipeline"`
		HTTPStatus int            `json:"http_status"`
		Status     string         `json:"status"`
		Output     map[string]any `json:"output"`
	}
	if err := json.Unmarshal(queryEnv.Data, &queryData); err != nil {
		t.Fatalf("unmarshal query data: %v", err)
	}
	if queryData.Pipeline != "auth.me" || queryData.HTTPStatus != 200 || queryData.Status != "completed" || queryData.Output["name"] != "bob" {
		t.Fatalf("unexpected query data: %+v", queryData)
	}

	// 4. Cmd demo.note with ordinary user token & --input (--json + command alias).
	cmdJSON, err := execute(t, "client", "cmd", "demo.note", "--config", cfgPath, "--input", `{"note":"hello-96"}`, "--json")
	mustExitCode(t, err, ExitOK)
	cmdEnv := decodeEnvelope(t, cmdJSON)
	if !cmdEnv.OK || cmdEnv.Command != "cmd" || cmdEnv.ExitCode != ExitOK {
		t.Fatalf("unexpected cmd envelope: %+v", cmdEnv)
	}
	var cmdData struct {
		Pipeline string         `json:"pipeline"`
		Status   string         `json:"status"`
		Output   map[string]any `json:"output"`
	}
	if err := json.Unmarshal(cmdEnv.Data, &cmdData); err != nil || cmdData.Pipeline != "demo.note" || cmdData.Output["actor"] != "bob" || cmdData.Output["note"] != "hello-96" {
		t.Fatalf("unexpected cmd data: %+v err=%v", cmdData, err)
	}
	aliasOut, err := execute(t, "client", "command", "demo.note", "--config", cfgPath, "--input", `{"note":"alias"}`)
	mustExitCode(t, err, ExitOK)
	if !strings.Contains(aliasOut, `"alias"`) {
		t.Fatalf("command alias output = %q", aliasOut)
	}

	// 5. Failure scenarios against real server:
	// 5a. 403 Forbidden (non-admin bob calling admin-only pipeline) -> ExitAuth (3).
	forbidOut, err := execute(t, "client", "query", "admin.secret_info", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitAuth)
	forbidEnv := decodeEnvelope(t, forbidOut)
	if forbidEnv.OK || forbidEnv.ExitCode != ExitAuth || forbidEnv.Error == nil || forbidEnv.Error.Code != "forbidden" || forbidEnv.Error.HTTPStatus != 403 || !strings.Contains(forbidEnv.Error.Message, "权限不足") {
		t.Fatalf("unexpected 403 envelope: %+v", forbidEnv)
	}

	// 5b. 404 Not Found -> ExitServerFailed (5).
	notFoundOut, err := execute(t, "client", "query", "no.such.pipeline", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitServerFailed)
	notFoundEnv := decodeEnvelope(t, notFoundOut)
	if notFoundEnv.OK || notFoundEnv.ExitCode != ExitServerFailed || notFoundEnv.Error == nil || notFoundEnv.Error.Code != "not_found" || notFoundEnv.Error.HTTPStatus != 404 || !strings.Contains(notFoundEnv.Error.Message, "不存在") {
		t.Fatalf("unexpected 404 envelope: %+v", notFoundEnv)
	}

	// 5c. 400 Bad Request (command pipeline called via query -> ErrInvalidKind) -> ExitServerFailed (5).
	badKindOut, err := execute(t, "client", "query", "demo.note", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitServerFailed)
	badKindEnv := decodeEnvelope(t, badKindOut)
	if badKindEnv.OK || badKindEnv.ExitCode != ExitServerFailed || badKindEnv.Error == nil || badKindEnv.Error.Code != "bad_request" || badKindEnv.Error.HTTPStatus != 400 {
		t.Fatalf("unexpected 400 envelope: %+v", badKindEnv)
	}

	// 5d. Revoke bob's token -> 401 Unauthorized -> ExitAuth (3) without leaking token.
	if out, err := execute(t, "ops", "auth", "user", "revoke-token", "--config", cfgPath, bobID, bobTokID); err != nil {
		t.Fatalf("revoke bob token: %v\n%s", err, out)
	}
	unauthOut, err := execute(t, "client", "query", "auth.me", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitAuth)
	if strings.Contains(unauthOut, bobToken) {
		t.Fatalf("401 output leaked token:\n%s", unauthOut)
	}
	unauthEnv := decodeEnvelope(t, unauthOut)
	if unauthEnv.OK || unauthEnv.ExitCode != ExitAuth || unauthEnv.Error == nil || unauthEnv.Error.Code != "unauthorized" || (unauthEnv.Error.HTTPStatus != 401 && unauthEnv.Error.HTTPStatus != 403) || !strings.Contains(unauthEnv.Error.Message, "认证失败") {
		t.Fatalf("unexpected revoked-token envelope: %+v errBody=%+v", unauthEnv, unauthEnv.Error)
	}

	// 6. Logout clears user token while preserving ops config and 0600 permission.
	logoutOut, err := execute(t, "client", "logout", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitOK)
	logoutEnv := decodeEnvelope(t, logoutOut)
	if !logoutEnv.OK || logoutEnv.Command != "logout" || !strings.Contains(string(logoutEnv.Data), `"cleared":true`) {
		t.Fatalf("unexpected logout envelope: %+v", logoutEnv)
	}
	if finfo, err := os.Stat(cfgPath); err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("config perm after logout = %v err=%v, want 0600", finfo, err)
	}
	// Ops status still works after client logout!
	if opsOut, err := execute(t, "ops", "status", "--config", cfgPath); err != nil || !strings.Contains(opsOut, "status=running") {
		t.Fatalf("ops status broken after client logout: err=%v out=%s", err, opsOut)
	}
	// Subsequent client query reports unauthenticated (ExitAuth).
	noLoginOut, err := execute(t, "client", "query", "auth.me", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitAuth)
	noLoginEnv := decodeEnvelope(t, noLoginOut)
	if noLoginEnv.OK || noLoginEnv.ExitCode != ExitAuth || noLoginEnv.Error == nil || noLoginEnv.Error.Code != "unauthenticated" || !strings.Contains(noLoginEnv.Error.Message, "未登录") {
		t.Fatalf("unexpected unauthenticated envelope: %+v", noLoginEnv)
	}
	// Second logout is idempotent.
	logout2Out, err := execute(t, "client", "logout", "--config", cfgPath, "--json")
	mustExitCode(t, err, ExitOK)
	if !strings.Contains(logout2Out, `"cleared":false`) {
		t.Fatalf("second logout should report cleared=false, got: %s", logout2Out)
	}
}

func TestClientBinaryExitCodesAndStreams(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "hbots")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build hbots: %v\n%s", err, out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/query":
			if r.Header.Get("Authorization") != "Bearer valid-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid token"}`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		}
	}))
	t.Cleanup(srv.Close)

	// Allocate an immediately closed port for guaranteed connection refusal.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedURL := "http://" + ln.Addr().String()
	_ = ln.Close()

	cfgPath := filepath.Join(t.TempDir(), "none.yaml")
	runBin := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HBOTS_CONFIG="+cfgPath, "HBOTS_URL=", "HBOTS_TOKEN=", "BOTGATE_URL=", "BOTGATE_TOKEN=")
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec failed unexpectedly: %v", err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	cases := []struct {
		name      string
		args      []string
		wantCode  int
		jsonMode  bool
		wantErrIn string
	}{
		{"health ok json", []string{"client", "health", "--url", srv.URL, "--json"}, ExitOK, true, ""},
		{"usage missing pipeline json", []string{"client", "query", "--json"}, ExitUsage, true, "请指定流水线名称"},
		{"usage bad flag after json", []string{"client", "--json", "health", "--nope"}, ExitUsage, true, "参数错误"},
		{"usage bad flag before json", []string{"client", "query", "--bad-flag", "--json"}, ExitUsage, true, "参数错误"},
		{"usage bad flag before json on client root", []string{"client", "--bad-flag", "--json"}, ExitUsage, true, "参数错误"},
		{"usage invalid duration before json", []string{"client", "health", "--timeout=not-a-dur", "--json"}, ExitUsage, true, "参数错误"},
		{"usage unknown subcmd json", []string{"client", "unknown-subcmd", "--json"}, ExitUsage, true, "未知子命令"},
		{"usage unknown subcmd after json", []string{"client", "--json", "unknown-subcmd"}, ExitUsage, true, "未知子命令"},
		{"usage unknown subcmd text", []string{"client", "unknown-subcmd"}, ExitUsage, false, "未知子命令"},
		{"usage bad flag with json=false", []string{"client", "query", "--bad-flag", "--json=false"}, ExitUsage, false, "参数错误"},
		{"usage bad flag with json after dash", []string{"client", "query", "--bad-flag", "--", "--json"}, ExitUsage, false, "参数错误"},
		{"usage bad flag with json as input value", []string{"client", "query", "--input", "--json", "--bad-flag"}, ExitUsage, false, "参数错误"},
		{"usage invalid input text", []string{"client", "query", "auth.me", "--input", "[]"}, ExitUsage, false, "无效的输入参数"},
		{"auth unauthenticated json", []string{"client", "query", "auth.me", "--url", srv.URL, "--json"}, ExitAuth, true, "未登录"},
		{"auth 401 text", []string{"client", "query", "auth.me", "--url", srv.URL, "--token", "wrong"}, ExitAuth, false, "认证失败"},
		{"unreachable closed port json", []string{"client", "health", "--url", closedURL, "--json"}, ExitUnreachable, true, "无法连接服务端"},
		{"server 500 json", []string{"client", "query", "auth.me", "--url", srv.URL, "--token", "valid-tok", "--json"}, ExitServerFailed, true, "服务端返回失败"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runBin(tc.args...)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d\nstdout=%s\nstderr=%s", code, tc.wantCode, stdout, stderr)
			}
			if tc.jsonMode {
				if stderr != "" {
					t.Fatalf("--json should keep stderr empty, got %q", stderr)
				}
				env := decodeEnvelope(t, stdout)
				if env.ExitCode != tc.wantCode {
					t.Fatalf("json exit_code = %d, want %d", env.ExitCode, tc.wantCode)
				}
				if tc.wantCode == ExitOK {
					if !env.OK {
						t.Fatalf("expected ok=true: %+v", env)
					}
				} else {
					if env.OK || env.Error == nil || !strings.Contains(env.Error.Message, tc.wantErrIn) {
						t.Fatalf("expected error containing %q, got %+v", tc.wantErrIn, env)
					}
				}
			} else {
				if stdout != "" {
					t.Fatalf("text error should keep stdout empty, got %q", stdout)
				}
				if !strings.Contains(stderr, tc.wantErrIn) {
					t.Fatalf("stderr = %q, want substring %q", stderr, tc.wantErrIn)
				}
			}
		})
	}
}

func TestClientLoginPreflightInteractiveAndValidation(t *testing.T) {
	clearClientEnv(t)

	// 1. Blank --token fails closed even when HBOTS_TOKEN is set.
	t.Setenv("HBOTS_TOKEN", testClientToken)
	cfgPath := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	out, err := execute(t, "client", "login", "--config", cfgPath, "--url", "http://127.0.0.1:8080", "--token", "  ")
	mustExitCode(t, err, ExitUsage)
	if strings.Contains(out+err.Error(), testClientToken) {
		t.Fatalf("blank --token leaked env token")
	}
	t.Setenv("HBOTS_TOKEN", "")

	// 2. Missing token with empty stdin fails with ExitUsage.
	_, err = execute(t, "client", "login", "--config", cfgPath, "--url", "http://127.0.0.1:8080")
	mustExitCode(t, err, ExitUsage)
	if !strings.Contains(err.Error(), "缺少用户凭据") {
		t.Fatalf("err = %v", err)
	}

	// 3. Invalid URL fails with ExitUsage.
	_, err = execute(t, "client", "login", "--config", cfgPath, "--url", "ftp://bad", "--token", "tok")
	mustExitCode(t, err, ExitUsage)
	if !strings.Contains(err.Error(), "无效的服务端地址") {
		t.Fatalf("err = %v", err)
	}

	// 4. Dangling symlink parent fails preflight CheckWritable without deleting symlink.
	base := t.TempDir()
	danglingDir := filepath.Join(base, ".hbots")
	if err := os.Symlink(filepath.Join(base, "missing-target"), danglingDir); err != nil {
		t.Fatal(err)
	}
	_, err = execute(t, "client", "login", "--config", filepath.Join(danglingDir, "config.yaml"), "--url", "http://127.0.0.1:8080", "--token", "tok")
	mustExitCode(t, err, ExitUsage)
	if !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("dangling symlink err = %v", err)
	}
	if info, lerr := os.Lstat(danglingDir); lerr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dangling symlink altered: info=%v err=%v", info, lerr)
	}

	// 5. Read-only directory fails preflight CheckWritable.
	if os.Geteuid() != 0 {
		roDir := filepath.Join(t.TempDir(), ".hbots")
		if err := os.MkdirAll(roDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })
		_, err = execute(t, "client", "login", "--config", filepath.Join(roDir, "config.yaml"), "--url", "http://127.0.0.1:8080", "--token", "tok")
		mustExitCode(t, err, ExitUsage)
		if !strings.Contains(err.Error(), "不可写") {
			t.Fatalf("ro dir err = %v", err)
		}
	}

	// 6. Interactive TTY login reads URL without over-buffering and hides token via readPassword.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	_, _ = io.WriteString(w, "http://127.0.0.1:9999/\n"+testClientToken+"\n")
	_ = w.Close()

	origTTY := isTerminal
	origReadPassword := readPassword
	isTerminal = func(fd uintptr) bool { return fd == r.Fd() }
	var readPwdCalled bool
	var readPwdFD int
	readPassword = func(fd int) ([]byte, error) {
		readPwdCalled = true
		readPwdFD = fd
		raw, rerr := io.ReadAll(r)
		return bytes.TrimRight(raw, "\r\n"), rerr
	}
	t.Cleanup(func() {
		isTerminal = origTTY
		readPassword = origReadPassword
	})

	ttyCfg := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	cmd := newRootCmd()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetIn(r)
	cmd.SetArgs([]string{"client", "login", "--config", ttyCfg})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("interactive login: %v (stderr=%s)", err, errBuf.String())
	}
	if !readPwdCalled || readPwdFD != int(r.Fd()) {
		t.Fatalf("expected readPassword called with fd=%d, got called=%v fd=%d", int(r.Fd()), readPwdCalled, readPwdFD)
	}
	if !strings.HasSuffix(errBuf.String(), "用户 Token: \n") {
		t.Fatalf("expected newline after hidden token prompt, stderr=%q", errBuf.String())
	}
	if strings.Contains(outBuf.String()+errBuf.String(), testClientToken) {
		t.Fatalf("interactive login leaked token")
	}
	loaded, err := config.Load(ttyCfg)
	if err != nil || loaded.GatewayURL != "http://127.0.0.1:9999" || loaded.AccessToken != testClientToken {
		t.Fatalf("interactive saved config = %+v err=%v", loaded, err)
	}

	// 7. Interactive TTY readPassword failure returns ExitUsage and still emits newline.
	r2, w2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r2.Close() })
	_ = w2.Close()
	isTerminal = func(fd uintptr) bool { return fd == r2.Fd() }
	readPassword = func(int) ([]byte, error) { return nil, errors.New("tty aborted") }
	cmd2 := newRootCmd()
	var errBuf2 bytes.Buffer
	cmd2.SetOut(io.Discard)
	cmd2.SetErr(&errBuf2)
	cmd2.SetIn(r2)
	cmd2.SetArgs([]string{"client", "login", "--config", ttyCfg, "--url", "http://127.0.0.1:9999"})
	err = cmd2.Execute()
	mustExitCode(t, err, ExitUsage)
	if !strings.Contains(err.Error(), "从终端读取用户凭据失败") {
		t.Fatalf("unexpected readPassword err: %v", err)
	}
	if !strings.HasSuffix(errBuf2.String(), "用户 Token: \n") {
		t.Fatalf("expected newline on readPassword error, stderr=%q", errBuf2.String())
	}

	// 8. Non-TTY stdin login does not call readPassword.
	isTerminal = func(uintptr) bool { return false }
	readPassword = func(int) ([]byte, error) {
		t.Fatal("readPassword must not be called for non-TTY stdin")
		return nil, nil
	}
	pipeCfg := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	if _, err := executeIn(t, testClientToken+"\n", "client", "login", "--config", pipeCfg, "--url", "http://127.0.0.1:8080"); err != nil {
		t.Fatalf("non-TTY login failed: %v", err)
	}
}

func TestClientLoginSaveConfigFailureExitUsage(t *testing.T) {
	clearClientEnv(t)
	origSave := saveClientConfig
	saveClientConfig = func(string, string, string) error {
		return errors.New("simulated save failure")
	}
	t.Cleanup(func() { saveClientConfig = origSave })

	cfgPath := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	out, err := execute(t, "client", "login", "--config", cfgPath, "--url", "http://127.0.0.1:8080", "--token", testClientToken, "--json")
	mustExitCode(t, err, ExitUsage)
	if strings.Contains(out+err.Error(), testClientToken) {
		t.Fatalf("save failure leaked token: out=%s err=%v", out, err)
	}
	env := decodeEnvelope(t, out)
	if env.OK || env.Command != "login" || env.ExitCode != ExitUsage || env.Error == nil || env.Error.Code != "config_error" || !strings.Contains(env.Error.Message, "保存客户端配置失败") {
		t.Fatalf("unexpected save failure envelope: %+v errBody=%+v", env, env.Error)
	}
}

func TestClientJSONOutputPreservesLargeIntegerPrecision(t *testing.T) {
	clearClientEnv(t)

	const (
		bigInt  = "9007199254740993"
		bigUInt = "18446744073709551615"
	)

	var lastReqBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lastReqBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"run_id":"run-big","status":"completed","output":{"id":` + bigInt + `,"u64":` + bigUInt + `,"nested":[` + bigInt + `]}}`))
	}))
	t.Cleanup(srv.Close)

	for _, subcmd := range []string{"query", "cmd"} {
		t.Run(subcmd, func(t *testing.T) {
			out, err := execute(t, "client", subcmd, "precision.job", "--url", srv.URL, "--token", testClientToken, "--input", `{"id":`+bigInt+`}`, "--json")
			mustExitCode(t, err, ExitOK)
			if !strings.Contains(lastReqBody, bigInt) {
				t.Fatalf("request lost large integer precision: %s", lastReqBody)
			}
			if !strings.Contains(out, bigInt) || strings.Contains(out, "9007199254740992") {
				t.Fatalf("%s --json lost bigInt precision:\n%s", subcmd, out)
			}
			if !strings.Contains(out, bigUInt) {
				t.Fatalf("%s --json lost bigUInt precision:\n%s", subcmd, out)
			}
			env := decodeEnvelope(t, out)
			if !env.OK || env.Command != subcmd {
				t.Fatalf("unexpected envelope: %+v", env)
			}
			dec := json.NewDecoder(bytes.NewReader(env.Data))
			dec.UseNumber()
			var data struct {
				Output map[string]any `json:"output"`
			}
			if err := dec.Decode(&data); err != nil {
				t.Fatalf("decode data: %v", err)
			}
			if got := data.Output["id"]; got != json.Number(bigInt) {
				t.Fatalf("output.id = %v (%T), want json.Number(%s)", got, got, bigInt)
			}
			if got := data.Output["u64"]; got != json.Number(bigUInt) {
				t.Fatalf("output.u64 = %v (%T), want json.Number(%s)", got, got, bigUInt)
			}
		})
	}
}

func TestValidateServerURLRejectsUnsafeForms(t *testing.T) {
	clearClientEnv(t)

	invalidCases := []struct {
		name      string
		raw       string
		wantSub   string
		forbidSub string
	}{
		{"url parse failure with secret", "http://user:secret@[::1", "http:// 或 https://", "secret"},
		{"non-http scheme with secret", "ftp://user:secret@host", "http:// 或 https://", "secret"},
		{"empty host with secret", "http://user:secret@", "http:// 或 https://", "secret"},
		{"userinfo with password", "http://user:s3cr3t@127.0.0.1:8080", "用户信息", "s3cr3t"},
		{"userinfo with secret", "http://user:secret@example.com", "用户信息", "secret"},
		{"userinfo username only", "https://alice@example.com", "用户信息", "alice"},
		{"empty userinfo", "http://@127.0.0.1:8080", "用户信息", "127.0.0.1"},
		{"query params with secret", "http://example.com?token=secret", "查询参数", "secret"},
		{"query params", "http://127.0.0.1:8080?foo=bar", "查询参数", "foo=bar"},
		{"force empty query", "http://127.0.0.1:8080/?", "查询参数", "127.0.0.1"},
		{"fragment with secret", "http://example.com#secret", "片段标识", "secret"},
		{"fragment", "http://127.0.0.1:8080#frag", "片段标识", "#frag"},
		{"empty trailing fragment", "http://127.0.0.1:8080/#", "片段标识", "127.0.0.1"},
		{"non-http scheme", "ftp://127.0.0.1:8080", "http:// 或 https://", "127.0.0.1"},
		{"empty host", "http://:8080", "http:// 或 https://", ":8080"},
	}

	cfgPath := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateServerURL(tc.raw); err == nil {
				t.Fatalf("validateServerURL(%q) unexpectedly succeeded", tc.raw)
			} else {
				if !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("validateServerURL(%q) err = %q, want substring %q", tc.raw, err.Error(), tc.wantSub)
				}
				if tc.forbidSub != "" && strings.Contains(err.Error(), tc.forbidSub) {
					t.Fatalf("validateServerURL(%q) leaked %q in err = %q", tc.raw, tc.forbidSub, err.Error())
				}
			}
			out, err := execute(t, "client", "login", "--config", cfgPath, "--url", tc.raw, "--token", "tok", "--json")
			mustExitCode(t, err, ExitUsage)
			if tc.forbidSub != "" && strings.Contains(out+err.Error(), tc.forbidSub) {
				t.Fatalf("login with %q leaked %q: out=%s err=%v", tc.raw, tc.forbidSub, out, err)
			}
			env := decodeEnvelope(t, out)
			if env.OK || env.ExitCode != ExitUsage || env.Error == nil || !strings.Contains(env.Error.Message, tc.wantSub) {
				t.Fatalf("login with %q unexpected envelope: %+v errBody=%+v", tc.raw, env, env.Error)
			}
			healthOut, healthErr := execute(t, "client", "health", "--config", cfgPath, "--url", tc.raw)
			mustExitCode(t, healthErr, ExitUsage)
			if !strings.Contains(healthErr.Error(), tc.wantSub) {
				t.Fatalf("health with %q err = %q, want substring %q", tc.raw, healthErr.Error(), tc.wantSub)
			}
			if tc.forbidSub != "" && strings.Contains(healthOut+healthErr.Error(), tc.forbidSub) {
				t.Fatalf("health with %q leaked %q: out=%s err=%v", tc.raw, tc.forbidSub, healthOut, healthErr)
			}
		})
	}

	validCases := map[string]string{
		"http://127.0.0.1:8080/":       "http://127.0.0.1:8080",
		"https://api.example.com/v1/":  "https://api.example.com/v1",
		"http://[::1]:8080/":           "http://[::1]:8080",
		"  https://botgate.local:8443": "https://botgate.local:8443",
	}
	for raw, want := range validCases {
		got, err := validateServerURL(raw)
		if err != nil || got != want {
			t.Fatalf("validateServerURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}
}

func TestClientInputFilesAsyncRedactionAndPrecedence(t *testing.T) {
	clearClientEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/command":
			var p map[string]any
			_ = json.Unmarshal(body, &p)
			if p["pipeline"] == "slow.job" {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"run_id":"run-async-1","status":"pending"}`))
				return
			}
			if p["pipeline"] == "fail.job" {
				_, _ = w.Write([]byte(`{"run_id":"run-fail-1","status":"failed"}`))
				return
			}
			_, _ = w.Write([]byte(`{"run_id":"run-ok","status":"completed","output":{"echo":` + string(body) + `}}`))
		case "/v1/query":
			if r.Header.Get("Authorization") != "Bearer "+testClientToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"bad token ` + testClientToken + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"run_id":"q-1","status":"completed","output":{"ok":true}}`))
		}
	}))
	t.Cleanup(srv.Close)

	// Async 202 command succeeds with run_id and pending status.
	out, err := execute(t, "client", "cmd", "slow.job", "--url", srv.URL, "--token", testClientToken, "--json")
	mustExitCode(t, err, ExitOK)
	env := decodeEnvelope(t, out)
	if !env.OK || !strings.Contains(string(env.Data), `"run_id":"run-async-1"`) || !strings.Contains(string(env.Data), `"http_status":202`) {
		t.Fatalf("unexpected async cmd json: %s", out)
	}

	// Pipeline returning status=failed exits with ExitServerFailed.
	failOut, err := execute(t, "client", "cmd", "fail.job", "--url", srv.URL, "--token", testClientToken, "--json")
	mustExitCode(t, err, ExitServerFailed)
	if !strings.Contains(failOut, `"pipeline_failed"`) {
		t.Fatalf("expected pipeline_failed, got %s", failOut)
	}

	// --input-file from file and from stdin ("-").
	inFile := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(inFile, []byte(`{"from":"file"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fileOut, err := execute(t, "client", "cmd", "echo", "--url", srv.URL, "--token", testClientToken, "--input-file", inFile)
	mustExitCode(t, err, ExitOK)
	if !strings.Contains(fileOut, `"from":"file"`) {
		t.Fatalf("--input-file output = %s", fileOut)
	}
	stdinOut, err := executeIn(t, `{"from":"stdin"}`, "client", "cmd", "echo", "--url", srv.URL, "--token", testClientToken, "--input-file", "-")
	mustExitCode(t, err, ExitOK)
	if !strings.Contains(stdinOut, `"from":"stdin"`) {
		t.Fatalf("--input-file - output = %s", stdinOut)
	}

	// Conflicting --input and --input-file fails with ExitUsage.
	_, err = execute(t, "client", "cmd", "echo", "--url", srv.URL, "--token", testClientToken, "--input", `{}`, "--input-file", inFile)
	mustExitCode(t, err, ExitUsage)

	// Invalid JSON inputs fail with ExitUsage.
	for _, raw := range []string{`[1,2]`, `null`, `{invalid`} {
		_, err = execute(t, "client", "query", "auth.me", "--url", srv.URL, "--token", testClientToken, "--input", raw)
		mustExitCode(t, err, ExitUsage)
	}

	// Precedence: flag > HBOTS_* > BOTGATE_* > config, and blank --token fails closed.
	cfgPath := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	if err := config.SaveClient(cfgPath, srv.URL, "cfg-bad"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_TOKEN", testClientToken)
	if _, err := execute(t, "client", "query", "auth.me", "--config", cfgPath); err != nil {
		t.Fatalf("BOTGATE_TOKEN should override config: %v", err)
	}
	t.Setenv("HBOTS_TOKEN", "hbots-bad")
	_, err = execute(t, "client", "query", "auth.me", "--config", cfgPath)
	mustExitCode(t, err, ExitAuth)
	if _, err := execute(t, "client", "query", "auth.me", "--config", cfgPath, "--token", testClientToken); err != nil {
		t.Fatalf("--token should override HBOTS_TOKEN: %v", err)
	}
	_, err = execute(t, "client", "query", "auth.me", "--config", cfgPath, "--token", "  ")
	mustExitCode(t, err, ExitAuth)

	// Token redaction on server 401 echoing secret.
	leakSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"rejected ` + testClientToken + `"}`))
	}))
	t.Cleanup(leakSrv.Close)
	leakOut, err := execute(t, "client", "query", "auth.me", "--url", leakSrv.URL, "--token", testClientToken, "--json")
	mustExitCode(t, err, ExitAuth)
	if strings.Contains(leakOut+err.Error(), testClientToken) {
		t.Fatalf("token leaked in 401 output: %s / %v", leakOut, err)
	}

	// Timeout returns ExitUnreachable.
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(slowSrv.Close)
	_, err = execute(t, "client", "health", "--url", slowSrv.URL, "--timeout", "20ms")
	mustExitCode(t, err, ExitUnreachable)
}

func TestClientHelpIndependentAndNoTokenLeak(t *testing.T) {
	clearClientEnv(t)
	t.Setenv("HBOTS_TOKEN", testClientToken)
	t.Setenv("BOTGATE_TOKEN", testClientToken)

	out, err := execute(t, "client", "--help")
	if err != nil {
		t.Fatalf("client --help: %v", err)
	}
	for _, want := range []string{"login", "logout", "health", "query", "cmd", "daemon", "tui", "--json", "--config"} {
		if !strings.Contains(out, want) {
			t.Fatalf("client --help missing %q:\n%s", want, out)
		}
	}
	for _, banned := range []string{"wizard", testClientToken} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(banned)) {
			t.Fatalf("client --help should not contain %q:\n%s", banned, out)
		}
	}

	qHelp, err := execute(t, "client", "query", "--help")
	if err != nil {
		t.Fatalf("client query --help: %v", err)
	}
	for _, want := range []string{"query <pipeline>", "--input", "--input-file", "--json"} {
		if !strings.Contains(qHelp, want) {
			t.Fatalf("client query --help missing %q:\n%s", want, qHelp)
		}
	}
}
