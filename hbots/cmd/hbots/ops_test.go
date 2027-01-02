package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	opsconfig "github.com/SongZihuan/hbots/hbots/internal/ops/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	servercfg "github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
)

type remoteOpsServer struct {
	execBase string
	opsBase  string
	home     string
	pair     *opsapi.PairManager
}

func startRemoteOpsServer(t *testing.T, splitOps bool) remoteOpsServer {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keys", name), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	authMe := `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`
	if err := os.WriteFile(filepath.Join(dir, "pipelines", "auth.me.star"), []byte(authMe), 0o644); err != nil {
		t.Fatal(err)
	}
	allocAddr := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}
	execAddr := allocAddr()
	opsAddr := ""
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + execAddr + "\"\n"
	if splitOps {
		opsAddr = allocAddr()
		cfgYAML += "    ops_addr: \"" + opsAddr + "\"\n"
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := servercfg.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
	pm := opsapi.NewPairManager()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			h, err := app.New(cfg)
			if err != nil {
				return err
			}
			return h.ServeWithOptions(ctx, app.ServeOptions{Pair: pm})
		}()
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("app Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	waitHTTP(t, "http://"+execAddr+"/healthz")
	opsBase := "http://" + execAddr
	if opsAddr != "" {
		opsBase = "http://" + opsAddr
	}
	return remoteOpsServer{execBase: "http://" + execAddr, opsBase: opsBase, home: dir, pair: pm}
}

func TestOpsCLIEndToEndRemoteOnly(t *testing.T) {
	srv := startRemoteOpsServer(t, true)
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	// Prepare independent client config and ops config files.
	clientDir := filepath.Join(t.TempDir(), ".hbots")
	clientCfgPath := filepath.Join(clientDir, "config.yaml")
	if err := config.Save(clientCfgPath, config.Config{
		GatewayURL:  srv.execBase,
		AccessToken: "existing_human_token",
	}); err != nil {
		t.Fatal(err)
	}
	clientBefore, err := os.ReadFile(clientCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(clientDir, "ops.yaml")

	// 1. Pair using one-time pairing code -> writes 0600 ops.yaml without touching client config or server data dir.
	issuedPair, err := srv.pair.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatalf("pair.Issue: %v", err)
	}
	pairOut, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, "--name", "rootadmin", issuedPair.Code)
	if err != nil {
		t.Fatalf("ops pair: %v\n%s", err, pairOut)
	}
	if !strings.Contains(pairOut, "配对成功") || !strings.Contains(pairOut, "name=rootadmin") {
		t.Fatalf("unexpected pair output:\n%s", pairOut)
	}
	if dinfo, err := os.Stat(clientDir); err != nil || dinfo.Mode().Perm() != 0o700 {
		t.Fatalf("client dir perm = %v err=%v, want 0700", dinfo, err)
	}
	if finfo, err := os.Stat(cfgPath); err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("ops config perm = %v err=%v, want 0600", finfo, err)
	}
	loadedCfg, err := opsconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if loadedCfg.OpsURL != srv.opsBase || loadedCfg.OpsToken == "" {
		t.Fatalf("saved ops config invalid: %+v", loadedCfg)
	}
	if clientAfter, err := os.ReadFile(clientCfgPath); err != nil || string(clientAfter) != string(clientBefore) {
		t.Fatalf("client config modified by ops pair: err=%v", err)
	}
	if strings.Contains(pairOut, loadedCfg.OpsToken) {
		t.Fatalf("ops pair echoed raw admin token to stdout")
	}

	// Reusing the same pairing code fails with clear Chinese error.
	if _, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, issuedPair.Code); err == nil || !strings.Contains(err.Error(), "配对失败") {
		t.Fatalf("reused pairing code err = %v, want Chinese pair error", err)
	}

	// 2. Status via saved config (no --ops-url or --ops-token flags).
	stOut, err := execute(t, "ops", "status", "--config", cfgPath)
	if err != nil {
		t.Fatalf("ops status: %v\n%s", err, stOut)
	}
	for _, want := range []string{"status=running", "version=", "started_at=", "addr=", "ops_addr=", "seal_public_key="} {
		if !strings.Contains(stOut, want) {
			t.Fatalf("ops status missing %q:\n%s", want, stOut)
		}
	}

	// Override precedence: env overrides config, CLI flag overrides env.
	t.Setenv("HBOTS_OPS_TOKEN", "bad-env-token")
	if _, err := execute(t, "ops", "status", "--config", cfgPath); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("env override bad token err = %v, want 401 Chinese error", err)
	}
	if out, err := execute(t, "ops", "status", "--config", cfgPath, "--ops-token", loadedCfg.OpsToken); err != nil || !strings.Contains(out, "status=running") {
		t.Fatalf("flag override token failed: err=%v out=%s", err, out)
	}
	t.Setenv("HBOTS_OPS_TOKEN", "")

	// 3. User full lifecycle: create, list, issue-token, set-roles, freeze, unfreeze, list-tokens, revoke-token.
	createdOut, err := execute(t, "ops", "auth", "user", "create", "--config", cfgPath, "--name", "alice", "--role", "ops")
	if err != nil {
		t.Fatalf("ops auth user create: %v\n%s", err, createdOut)
	}
	if !strings.Contains(createdOut, "name=alice") || !strings.Contains(createdOut, "roles=ops") {
		t.Fatalf("unexpected create output: %s", createdOut)
	}
	aliceID := fieldValue(t, createdOut, "id=")

	listUsersOut, err := execute(t, "ops", "auth", "user", "list", "--config", cfgPath)
	if err != nil || !strings.Contains(listUsersOut, "name=rootadmin") || !strings.Contains(listUsersOut, aliceID) {
		t.Fatalf("ops auth user list: err=%v out=%s", err, listUsersOut)
	}

	issueOut, err := execute(t, "ops", "auth", "user", "issue-token", "--config", cfgPath, aliceID)
	if err != nil {
		t.Fatalf("ops auth user issue-token: %v\n%s", err, issueOut)
	}
	aliceToken := extractPlainToken(t, issueOut)
	aliceTokID := fieldValue(t, issueOut, "id=")

	// Non-admin alice token gets 403 Chinese error on ops status.
	if _, err := execute(t, "ops", "status", "--config", cfgPath, "--ops-token", aliceToken); err == nil || !strings.Contains(err.Error(), "权限不足") {
		t.Fatalf("non-admin ops status err = %v, want 403 Chinese error", err)
	}

	// Promote alice to admin -> her token works on ops status.
	rolesOut, err := execute(t, "ops", "auth", "user", "set-roles", "--config", cfgPath, aliceID, "--role", "admin", "--role", "ops")
	if err != nil || !strings.Contains(rolesOut, "admin") {
		t.Fatalf("ops auth user set-roles: err=%v out=%s", err, rolesOut)
	}
	if out, err := execute(t, "ops", "status", "--config", cfgPath, "--ops-token", aliceToken); err != nil || !strings.Contains(out, "status=running") {
		t.Fatalf("promoted alice status: err=%v out=%s", err, out)
	}

	// Freeze alice -> token rejected with 401.
	freezeOut, err := execute(t, "ops", "auth", "user", "freeze", "--config", cfgPath, aliceID)
	if err != nil || !strings.Contains(freezeOut, "status=frozen") {
		t.Fatalf("ops auth user freeze: err=%v out=%s", err, freezeOut)
	}
	if _, err := execute(t, "ops", "status", "--config", cfgPath, "--ops-token", aliceToken); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("frozen alice status err = %v, want 401 Chinese error", err)
	}

	// Unfreeze alice -> token works again.
	unfreezeOut, err := execute(t, "ops", "auth", "user", "unfreeze", "--config", cfgPath, aliceID)
	if err != nil || !strings.Contains(unfreezeOut, "status=active") {
		t.Fatalf("ops auth user unfreeze: err=%v out=%s", err, unfreezeOut)
	}
	if out, err := execute(t, "ops", "status", "--config", cfgPath, "--ops-token", aliceToken); err != nil || !strings.Contains(out, "status=running") {
		t.Fatalf("unfrozen alice status: err=%v out=%s", err, out)
	}

	// List tokens never leaks plaintext.
	tokListOut, err := execute(t, "ops", "auth", "user", "list-tokens", "--config", cfgPath, aliceID)
	if err != nil || !strings.Contains(tokListOut, aliceTokID) || !strings.Contains(tokListOut, "revoked=false") {
		t.Fatalf("ops auth user list-tokens: err=%v out=%s", err, tokListOut)
	}
	if strings.Contains(tokListOut, aliceToken) {
		t.Fatalf("list-tokens leaked plaintext token:\n%s", tokListOut)
	}

	// Revoke token -> revoked=true and immediately rejected with 401.
	revokeOut, err := execute(t, "ops", "auth", "user", "revoke-token", "--config", cfgPath, aliceID, aliceTokID)
	if err != nil || !strings.Contains(revokeOut, "已吊销") {
		t.Fatalf("ops auth user revoke-token: err=%v out=%s", err, revokeOut)
	}
	tokListAfter, err := execute(t, "ops", "auth", "user", "list-tokens", "--config", cfgPath, aliceID)
	if err != nil || !strings.Contains(tokListAfter, "revoked=true") {
		t.Fatalf("list-tokens after revoke: err=%v out=%s", err, tokListAfter)
	}
	if _, err := execute(t, "ops", "status", "--config", cfgPath, "--ops-token", aliceToken); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("revoked alice token err = %v, want 401 Chinese error", err)
	}

	// 4. Secret lifecycle: client-side X25519 seal upload (stdin & --value-file), list, delete.
	stdinSecret := "super-secret-from-stdin-95"
	setOut, err := executeIn(t, stdinSecret+"\n", "ops", "secret", "set", "--config", cfgPath, "api_token")
	if err != nil || !strings.Contains(setOut, "api_token") {
		t.Fatalf("ops secret set stdin: err=%v out=%s", err, setOut)
	}
	if strings.Contains(setOut, stdinSecret) {
		t.Fatalf("ops secret set leaked plaintext:\n%s", setOut)
	}
	secFile := filepath.Join(t.TempDir(), "s.txt")
	fileSecret := "super-secret-from-file-95"
	if err := os.WriteFile(secFile, []byte(fileSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setFileOut, err := execute(t, "ops", "secret", "set", "--config", cfgPath, "--name", "file_token", "--value-file", secFile)
	if err != nil || strings.Contains(setFileOut, fileSecret) {
		t.Fatalf("ops secret set file: err=%v out=%s", err, setFileOut)
	}
	secListOut, err := execute(t, "ops", "secret", "list", "--config", cfgPath)
	if err != nil || !strings.Contains(secListOut, "api_token") || !strings.Contains(secListOut, "file_token") {
		t.Fatalf("ops secret list: err=%v out=%s", err, secListOut)
	}
	if strings.Contains(secListOut, stdinSecret) || strings.Contains(secListOut, fileSecret) {
		t.Fatalf("ops secret list leaked plaintext:\n%s", secListOut)
	}
	delSecOut, err := execute(t, "ops", "secret", "delete", "--config", cfgPath, "file_token")
	if err != nil || !strings.Contains(delSecOut, "已删除密钥 file_token") {
		t.Fatalf("ops secret delete: err=%v out=%s", err, delSecOut)
	}
	secListAfter, err := execute(t, "ops", "secret", "list", "--config", cfgPath)
	if err != nil || strings.Contains(secListAfter, "file_token") || !strings.Contains(secListAfter, "api_token") {
		t.Fatalf("ops secret list after delete: err=%v out=%s", err, secListAfter)
	}

	// 5. Pipeline lifecycle: list, check (valid + invalid), push (file + stdin), get (stdout + -o), delete.
	pipeListOut, err := execute(t, "ops", "pipeline", "list", "--config", cfgPath)
	if err != nil || !strings.Contains(pipeListOut, "name=auth.me") {
		t.Fatalf("ops pipeline list: err=%v out=%s", err, pipeListOut)
	}

	v1 := `pipeline(name = "demo.greet", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {"ver": "v1", "msg": "hi " + inputs.get("who", "world")}
`
	localPipe := filepath.Join(t.TempDir(), "demo.greet.star")
	if err := os.WriteFile(localPipe, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	chkOut, err := execute(t, "ops", "pipeline", "check", "--config", cfgPath, localPipe)
	if err != nil || !strings.Contains(chkOut, "流水线检查通过") || !strings.Contains(chkOut, "name=demo.greet") {
		t.Fatalf("ops pipeline check valid: err=%v out=%s", err, chkOut)
	}
	// Check must not persist or load pipeline.
	if _, err := execute(t, "ops", "pipeline", "get", "--config", cfgPath, "demo.greet"); err == nil || !strings.Contains(err.Error(), "目标资源不存在") {
		t.Fatalf("checked-only pipeline get err = %v, want 404 Chinese error", err)
	}

	// Invalid syntax check reports Chinese error with line/column.
	badPipe := filepath.Join(t.TempDir(), "demo.bad.star")
	if err := os.WriteFile(badPipe, []byte("pipeline(name = \"demo.bad\", kind = \"query\")\ndef guard(ctx, inputs:\n    return True\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, "ops", "pipeline", "check", "--config", cfgPath, badPipe); err == nil || !strings.Contains(err.Error(), "流水线校验失败") || !strings.Contains(err.Error(), ":2:") {
		t.Fatalf("ops pipeline check invalid err = %v", err)
	}

	// Push valid v1 (derives name from .star filename) -> hot-reloads immediately.
	pushOut, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, localPipe)
	if err != nil || !strings.Contains(pushOut, "已推送流水线") || !strings.Contains(pushOut, "name=demo.greet") {
		t.Fatalf("ops pipeline push: err=%v out=%s", err, pushOut)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "demo.greet", map[string]any{"who": "ops"}); !strings.Contains(body, `"v1"`) || !strings.Contains(body, `"hi ops"`) {
		t.Fatalf("query pushed v1 = %s", body)
	}

	// Get returns exact script on stdout and writes to -o file.
	gotOut, err := execute(t, "ops", "pipeline", "get", "--config", cfgPath, "demo.greet")
	if err != nil || gotOut != v1 {
		t.Fatalf("ops pipeline get: err=%v got=%q want=%q", err, gotOut, v1)
	}
	savedCopy := filepath.Join(t.TempDir(), "fetched.star")
	if _, err := execute(t, "ops", "pipeline", "get", "--config", cfgPath, "demo.greet", "-o", savedCopy); err != nil {
		t.Fatalf("ops pipeline get -o: %v", err)
	}
	if raw, err := os.ReadFile(savedCopy); err != nil || string(raw) != v1 {
		t.Fatalf("saved pipeline copy err=%v content=%q", err, string(raw))
	}

	// Update v2 via stdin.
	v2 := strings.Replace(v1, `"v1"`, `"v2"`, 1)
	if out, err := executeIn(t, v2, "ops", "pipeline", "push", "--config", cfgPath, "--name", "demo.greet"); err != nil || !strings.Contains(out, "已推送流水线") {
		t.Fatalf("ops pipeline push v2 stdin: err=%v out=%s", err, out)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "demo.greet", map[string]any{"who": "v2"}); !strings.Contains(body, `"v2"`) {
		t.Fatalf("query pushed v2 = %s", body)
	}

	// Push with invalid syntax fails with Chinese error and preserves running v2.
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, "demo.greet", badPipe); err == nil || !strings.Contains(err.Error(), "流水线校验失败") {
		t.Fatalf("ops pipeline push invalid err = %v", err)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "demo.greet", map[string]any{"who": "still-v2"}); !strings.Contains(body, `"v2"`) {
		t.Fatalf("pipeline broken after rejected push: %s", body)
	}

	// Delete pipeline -> unloaded immediately.
	delPipeOut, err := execute(t, "ops", "pipeline", "delete", "--config", cfgPath, "demo.greet")
	if err != nil || !strings.Contains(delPipeOut, "已删除流水线：demo.greet") {
		t.Fatalf("ops pipeline delete: err=%v out=%s", err, delPipeOut)
	}
	if _, err := execute(t, "ops", "pipeline", "get", "--config", cfgPath, "demo.greet"); err == nil || !strings.Contains(err.Error(), "目标资源不存在") {
		t.Fatalf("get deleted pipeline err = %v, want 404 Chinese error", err)
	}

	// Client-side argument & input validation errors are clear Chinese messages.
	if _, err := execute(t, "ops", "auth", "user", "create", "--config", cfgPath, "--name", "norole"); err == nil || !strings.Contains(err.Error(), "创建用户必须指定") {
		t.Fatalf("user create missing role err = %v", err)
	}
	if _, err := execute(t, "ops", "secret", "set", "--config", cfgPath, "empty_secret"); err == nil || !strings.Contains(err.Error(), "密钥值不能为空") {
		t.Fatalf("secret set empty err = %v", err)
	}

	// Verify server-side recovery pairing code works into a brand-new ~/.hbots/config.yaml (0700 dir, 0600 file).
	freshDir := filepath.Join(t.TempDir(), ".hbots")
	freshCfg := filepath.Join(freshDir, "config.yaml")
	recPair, err := srv.pair.Issue(commonopsapi.PairIssueRequest{Recover: "rootadmin", RevokeOld: true})
	if err != nil {
		t.Fatalf("pair.Issue recover: %v", err)
	}
	recOut, err := execute(t, "ops", "pair", "--config", freshCfg, "--ops-url", srv.opsBase, "--code", recPair.Code)
	if err != nil || !strings.Contains(recOut, "已吊销旧 Token 数量：1") {
		t.Fatalf("ops pair recover: err=%v out=%s", err, recOut)
	}
	if dinfo, err := os.Stat(freshDir); err != nil || dinfo.Mode().Perm() != 0o700 {
		t.Fatalf("fresh dir perm = %v err=%v, want 0700", dinfo, err)
	}
	if finfo, err := os.Stat(freshCfg); err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("fresh config perm = %v err=%v, want 0600", finfo, err)
	}
	if out, err := execute(t, "ops", "status", "--config", freshCfg); err != nil || !strings.Contains(out, "status=running") {
		t.Fatalf("status after recover pair: err=%v out=%s", err, out)
	}
	// Old token saved in cfgPath was revoked by --revoke-old.
	if _, err := execute(t, "ops", "status", "--config", cfgPath); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("old token after --revoke-old err = %v, want 401 Chinese error", err)
	}
	// Prove ops CLI never created or relied on server control.sock.
	if _, err := os.Stat(filepath.Join(srv.home, "control.sock")); !os.IsNotExist(err) {
		t.Fatalf("expected no control.sock on pure HTTP server: %v", err)
	}
}

func TestOpsCLIErrorExitCodeAndChineseMessage(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "nonexistent.yaml")
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")
	result := runCLI(t, "", "ops", "status", "--config", cfgPath)
	if result.Code == ExitOK {
		t.Fatalf("expected non-zero exit code when token is missing, output:\n%s", result.Stderr)
	}
	if result.Stdout != "" {
		t.Fatalf("expected empty stdout, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stderr, "缺少管理员 Token") {
		t.Fatalf("expected clear Chinese error on stderr, got:\n%s", result.Stderr)
	}
}

func TestOpsPairFailsFastOnUnwritableDirWithoutConsumingCode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping read-only directory test as root")
	}

	var pairHits atomic.Int32
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/ops/pair" {
			pairHits.Add(1)
		}
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer mockSrv.Close()

	roDir := filepath.Join(t.TempDir(), ".hbots")
	if err := os.MkdirAll(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })

	// 1. Real CLI binary returns non-zero exit code on read-only config dir and never calls /v1/ops/pair.
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")
	result := runCLI(t, "", "ops", "pair", "--config", filepath.Join(roDir, "config.yaml"), "--ops-url", mockSrv.URL, "ONE-TIME-CODE")
	if result.Code == ExitOK {
		t.Fatalf("expected non-zero exit code for read-only dir, stdout=%q stderr=%q", result.Stdout, result.Stderr)
	}
	if result.Stdout != "" {
		t.Fatalf("expected empty stdout on preflight failure, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stderr, "未消费配对码") {
		t.Fatalf("expected clear Chinese preflight error on stderr, got:\n%s", result.Stderr)
	}
	if hits := pairHits.Load(); hits != 0 {
		t.Fatalf("expected 0 /v1/ops/pair requests, got %d", hits)
	}

	// 2. Target path is a directory or unusable path (trailing /, /., /..) or under a dangling symlink -> fails before calling /v1/ops/pair.
	if _, err := execute(t, "ops", "pair", "--config", t.TempDir(), "--ops-url", mockSrv.URL, "ONE-TIME-CODE"); err == nil || !strings.Contains(err.Error(), "不能是目录") {
		t.Fatalf("expected directory error, got %v", err)
	}
	badPathBase := t.TempDir()
	sep := string(os.PathSeparator)
	for _, badCfg := range []string{
		filepath.Join(badPathBase, "missing") + sep,
		filepath.Join(badPathBase, "missing") + sep + ".",
		filepath.Join(badPathBase, "missing") + sep + "..",
	} {
		if _, err := execute(t, "ops", "pair", "--config", badCfg, "--ops-url", mockSrv.URL, "ONE-TIME-CODE"); err == nil || !strings.Contains(err.Error(), "不能是目录") {
			t.Fatalf("ops pair --config %q = %v, want directory/unusable path error", badCfg, err)
		}
	}
	danglingDir := filepath.Join(badPathBase, ".hbots")
	if err := os.Symlink(filepath.Join(badPathBase, "missing-target"), danglingDir); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	if _, err := execute(t, "ops", "pair", "--config", filepath.Join(danglingDir, "config.yaml"), "--ops-url", mockSrv.URL, "ONE-TIME-CODE"); err == nil || !strings.Contains(err.Error(), "悬空符号链接") {
		t.Fatalf("ops pair with dangling symlink parent = %v, want dangling symlink error", err)
	}
	if linfo, err := os.Lstat(danglingDir); err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dangling symlink was altered by ops pair preflight: info=%v err=%v", linfo, err)
	}
	if hits := pairHits.Load(); hits != 0 {
		t.Fatalf("expected 0 /v1/ops/pair requests for invalid/dangling targets, got %d", hits)
	}

	// 3. End-to-end proof against real server: failed read-only pair leaves one-time code valid for retry.
	srv := startRemoteOpsServer(t, true)
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")
	issued, err := srv.pair.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatalf("pair.Issue: %v", err)
	}
	if _, err := execute(t, "ops", "pair", "--config", filepath.Join(roDir, "config.yaml"), "--ops-url", srv.opsBase, issued.Code); err == nil {
		t.Fatal("expected pair into read-only dir to fail")
	}
	writableCfg := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	out, err := execute(t, "ops", "pair", "--config", writableCfg, "--ops-url", srv.opsBase, "--name", "rootadmin", issued.Code)
	if err != nil || !strings.Contains(out, "配对成功") {
		t.Fatalf("retry with unconsumed pairing code failed: err=%v out=%s", err, out)
	}
}

func TestOpsPairSaveFailurePrintsTokenAndRecoveryGuide(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping read-only directory test as root")
	}

	const issuedToken = "bg_admin_once_only_token_9527"
	cfgDir := filepath.Join(t.TempDir(), "ops-cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfgDir, 0o700) })
	cfgPath := filepath.Join(cfgDir, "config.yaml")

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ops/pair" {
			http.NotFound(w, r)
			return
		}
		// Simulate disk/permission failure occurring after preflight check passed and server consumed the code.
		if err := os.Chmod(cfgDir, 0o500); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{
				"id":     "u-admin-1",
				"name":   "rootadmin",
				"status": "active",
				"roles":  []string{"admin"},
			},
			"token":      issuedToken,
			"token_id":   "tok-admin-1",
			"created_at": time.Now().UTC().Format(time.RFC3339),
		})
	}))
	defer mockSrv.Close()

	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	result := runCLI(t, "", "ops", "pair", "--config", cfgPath, "--ops-url", mockSrv.URL, "ONE-TIME-CODE")
	if result.Code == ExitOK {
		t.Fatalf("expected non-zero exit code when SaveOps fails, stderr=%q", result.Stderr)
	}
	if result.Stdout != "" {
		t.Fatalf("expected empty stdout when SaveOps fails, got %q", result.Stdout)
	}
	for _, want := range []string{
		"服务端配对已成功，但写入本地配置文件失败",
		issuedToken,
		"ops_token",
		"HBOTS_OPS_TOKEN",
		"user_id=u-admin-1",
		"token_id=tok-admin-1",
	} {
		if !strings.Contains(result.Stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, result.Stderr)
		}
	}
}

func queryRemotePipeline(t *testing.T, execBase, token, pipeline string, inputs map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"pipeline": pipeline, "inputs": inputs})
	req, err := http.NewRequest(http.MethodPost, execBase+"/v1/query", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/query %s = %d %s", pipeline, resp.StatusCode, body)
	}
	return string(body)
}

func extractPlainToken(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	token := strings.TrimSpace(lines[len(lines)-1])
	if token == "" || strings.Contains(token, " ") {
		t.Fatalf("no token in output:\n%s", out)
	}
	return token
}

func fieldValue(t *testing.T, out, prefix string) string {
	t.Helper()
	for _, field := range strings.Fields(out) {
		if strings.HasPrefix(field, prefix) {
			return strings.TrimPrefix(field, prefix)
		}
	}
	t.Fatalf("missing %s in %s", prefix, out)
	return ""
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", url)
}

func TestOpsOAuthCLI(t *testing.T) {
	helpOut, err := execute(t, "ops", "auth", "oauth", "--help")
	if err != nil {
		t.Fatalf("ops auth oauth --help: %v", err)
	}
	for _, kw := range []string{"grant", "list-sessions", "revoke-session", "为指定用户签发一次性 OAuth 授权码"} {
		if !strings.Contains(helpOut, kw) {
			t.Fatalf("ops auth oauth --help missing %q:\n%s", kw, helpOut)
		}
	}
	if strings.Contains(helpOut, "非管理员") {
		t.Fatalf("ops auth oauth --help should not mention 非管理员:\n%s", helpOut)
	}

	srv := startRemoteOpsServer(t, true)
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	issued, err := srv.pair.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, issued.Code); err != nil {
		t.Fatalf("ops pair: %v\n%s", err, out)
	}
	userOut, err := execute(t, "ops", "auth", "user", "create", "--config", cfgPath, "--name", "alice", "--role", "bot")
	if err != nil {
		t.Fatalf("ops auth user create: %v\n%s", err, userOut)
	}
	aliceID := fieldValue(t, userOut, "id=")

	grantOut, err := execute(t, "ops", "auth", "oauth", "grant", "--config", cfgPath, "alice")
	if err != nil {
		t.Fatalf("ops auth oauth grant alice: %v\n%s", err, grantOut)
	}
	if !strings.Contains(grantOut, "alice") || !strings.Contains(grantOut, aliceID) || len(extractPlainToken(t, grantOut)) != 64 {
		t.Fatalf("unexpected ops auth oauth grant output:\n%s", grantOut)
	}
	if _, err := execute(t, "ops", "auth", "oauth", "grant", "--config", cfgPath, aliceID); err != nil {
		t.Fatalf("ops auth oauth grant aliceID: %v", err)
	}
	adminGrantOut, err := execute(t, "ops", "auth", "oauth", "grant", "--config", cfgPath, "admin")
	if err != nil {
		t.Fatalf("ops auth oauth grant admin: %v\n%s", err, adminGrantOut)
	}
	if !strings.Contains(adminGrantOut, "admin") || len(extractPlainToken(t, adminGrantOut)) != 64 {
		t.Fatalf("unexpected ops auth oauth grant admin output:\n%s", adminGrantOut)
	}
	if _, err := execute(t, "ops", "auth", "user", "freeze", "--config", cfgPath, aliceID); err != nil {
		t.Fatalf("ops auth user freeze alice: %v", err)
	}
	if _, err := execute(t, "ops", "auth", "oauth", "grant", "--config", cfgPath, aliceID); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected 409 for frozen user grant, got %v", err)
	}
	if _, err := execute(t, "ops", "auth", "oauth", "grant", "--config", cfgPath); err == nil {
		t.Fatal("expected error for missing user arg")
	}
	if _, err := execute(t, "ops", "auth", "oauth", "list-sessions", "--config", cfgPath, aliceID); err != nil {
		t.Fatalf("ops auth oauth list-sessions: %v", err)
	}
	if _, err := execute(t, "ops", "auth", "oauth", "revoke-session", "--config", cfgPath, aliceID, "missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected 404 on missing session revoke, got %v", err)
	}
}

func TestOpsSubcommandTreeAndRemovedLegacyCommands(t *testing.T) {
	opsHelp, err := execute(t, "ops", "--help")
	if err != nil {
		t.Fatalf("ops --help: %v", err)
	}
	gotOpsCmds := parseAvailableCommands(opsHelp)
	wantOpsCmds := map[string]bool{
		"auth":     true,
		"notify":   true,
		"pair":     true,
		"pipeline": true,
		"secret":   true,
		"status":   true,
	}
	gotOpsSet := make(map[string]bool, len(gotOpsCmds))
	for _, name := range gotOpsCmds {
		gotOpsSet[name] = true
		if !wantOpsCmds[name] {
			t.Errorf("ops --help listed unexpected command %q:\n%s", name, opsHelp)
		}
	}
	for name := range wantOpsCmds {
		if !gotOpsSet[name] {
			t.Errorf("ops --help missing expected command %q (got %v):\n%s", name, gotOpsCmds, opsHelp)
		}
	}
	for _, removed := range []string{"user", "oauth", "webhook"} {
		if gotOpsSet[removed] {
			t.Errorf("ops --help still exposes removed command %q:\n%s", removed, opsHelp)
		}
	}

	authHelp, err := execute(t, "ops", "auth", "--help")
	if err != nil {
		t.Fatalf("ops auth --help: %v", err)
	}
	if !strings.Contains(authHelp, "远程管理身份认证") {
		t.Errorf("ops auth --help missing description:\n%s", authHelp)
	}
	authSet := make(map[string]bool)
	for _, name := range parseAvailableCommands(authHelp) {
		authSet[name] = true
	}
	for _, sub := range []string{"user", "oauth"} {
		if !authSet[sub] {
			t.Errorf("ops auth --help missing subcommand %q:\n%s", sub, authHelp)
		}
	}

	notifyHelp, err := execute(t, "ops", "notify", "--help")
	if err != nil {
		t.Fatalf("ops notify --help: %v", err)
	}
	if !strings.Contains(notifyHelp, "远程管理通知与出站 Webhook") {
		t.Errorf("ops notify --help missing description:\n%s", notifyHelp)
	}
	notifySet := make(map[string]bool)
	for _, name := range parseAvailableCommands(notifyHelp) {
		notifySet[name] = true
	}
	if !notifySet["webhook"] {
		t.Errorf("ops notify --help missing subcommand webhook:\n%s", notifyHelp)
	}

	for _, args := range [][]string{
		{"ops", "auth", "user", "--help"},
		{"ops", "auth", "oauth", "--help"},
		{"ops", "notify", "webhook", "--help"},
	} {
		if _, err := execute(t, args...); err != nil {
			t.Errorf("expected %v to succeed, got %v", args, err)
		}
	}

	for _, args := range [][]string{
		{"ops", "user"},
		{"ops", "user", "list"},
		{"ops", "oauth"},
		{"ops", "oauth", "grant", "alice"},
		{"ops", "webhook"},
		{"ops", "webhook", "list"},
	} {
		_, err := execute(t, args...)
		if err == nil {
			t.Errorf("expected removed command %v to return an error", args)
			continue
		}
		if !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("expected removed command %v error to mention unknown command, got: %v", args, err)
		}
	}
}

func TestOpsPipelineTemplateListAndExportOffline(t *testing.T) {
	t.Setenv("HBOTS_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	// list works offline without pairing or server.
	listOut, err := execute(t, "ops", "pipeline", "template", "list")
	if err != nil {
		t.Fatalf("template list: %v\n%s", err, listOut)
	}
	for _, want := range []string{"name=github-pr-triage", "files=", "secrets=github_token", "description="} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("template list missing %q:\n%s", want, listOut)
		}
	}

	// Unknown template lists available templates.
	if _, err := execute(t, "ops", "pipeline", "template", "export", "no-such-template"); err == nil || !strings.Contains(err.Error(), "github-pr-triage") {
		t.Fatalf("unknown template export err = %v", err)
	}

	// Default target dir ./<template-name>.
	workDir := t.TempDir()
	t.Chdir(workDir)
	expDefaultOut, err := execute(t, "ops", "pipeline", "template", "export", "github-pr-triage")
	if err != nil {
		t.Fatalf("template export default dir: %v\n%s", err, expDefaultOut)
	}
	for _, want := range []string{"hbots ops pipeline push", "github_token", "hbots ops secret set"} {
		if !strings.Contains(expDefaultOut, want) {
			t.Fatalf("template export output missing %q:\n%s", want, expDefaultOut)
		}
	}
	defaultDir := filepath.Join(workDir, "github-pr-triage")
	if _, err := os.Stat(filepath.Join(defaultDir, "auth.me.star")); err != nil {
		t.Fatalf("missing exported auth.me.star: %v", err)
	}
	if _, err := os.Stat(filepath.Join(defaultDir, "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("config.yaml must not be exported: %v", err)
	}

	// Explicit target dir: Fail-Closed conflict check writes nothing and preserves existing file.
	customDir := filepath.Join(t.TempDir(), "tpl")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("# existing\n")
	conflictPath := filepath.Join(customDir, "auth.me.star")
	if err := os.WriteFile(conflictPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, "ops", "pipeline", "template", "export", "github-pr-triage", customDir); err == nil || !strings.Contains(err.Error(), "auth.me.star") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	if raw, err := os.ReadFile(conflictPath); err != nil || !bytes.Equal(raw, sentinel) {
		t.Fatalf("conflict file was altered: err=%v raw=%q", err, raw)
	}
	entries, err := os.ReadDir(customDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected only original file after conflict rejection, got %d entries (err=%v)", len(entries), err)
	}

	// --force overwrites existing files.
	if out, err := execute(t, "ops", "pipeline", "template", "export", "github-pr-triage", customDir, "--force"); err != nil {
		t.Fatalf("template export --force: %v\n%s", err, out)
	}
	after, err := os.ReadFile(conflictPath)
	if err != nil || bytes.Equal(after, sentinel) {
		t.Fatalf("expected conflict file to be overwritten by --force, err=%v", err)
	}
}

func TestOpsPipelinePushMultiFileAndCompatibility(t *testing.T) {
	srv := startRemoteOpsServer(t, true)
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	cfgPath := filepath.Join(t.TempDir(), ".hbots", "ops.yaml")
	issued, err := srv.pair.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, issued.Code); err != nil {
		t.Fatalf("ops pair: %v\n%s", err, out)
	}
	loadedCfg, err := opsconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	makeStar := func(dir, name, ver string) string {
		t.Helper()
		src := `pipeline(name = "` + name + `", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {"ver": "` + ver + `"}
`
		p := filepath.Join(dir, name+".star")
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dir := t.TempDir()
	p1 := makeStar(dir, "batch.one", "b1")
	p2 := makeStar(dir, "batch.two", "b2")
	p3 := makeStar(dir, "batch.three", "b3")
	bad := filepath.Join(dir, "batch.bad.star")
	if err := os.WriteFile(bad, []byte("pipeline(name = \"batch.bad\", kind = \"query\")\ndef guard(:\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reject multi-file push combined with --name, --file, or explicit pipeline name.
	for _, badArgs := range [][]string{
		{"ops", "pipeline", "push", "--config", cfgPath, "--name", "custom", p1, p2},
		{"ops", "pipeline", "push", "--config", cfgPath, "--file", p1, p2, p3},
		{"ops", "pipeline", "push", "--config", cfgPath, "explicit.name", p1, p2},
		{"ops", "pipeline", "push", "--config", cfgPath, p1, "not_a_star"},
	} {
		if _, err := execute(t, badArgs...); err == nil {
			t.Fatalf("expected error for args %v", badArgs)
		}
	}

	// Push 2 files at once.
	out2, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, p1, p2)
	if err != nil {
		t.Fatalf("multi push 2 files: %v\n%s", err, out2)
	}
	if !strings.Contains(out2, "batch.one") || !strings.Contains(out2, "batch.two") || !strings.Contains(out2, "共推送 2 条流水线") {
		t.Fatalf("unexpected 2-file push output:\n%s", out2)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "batch.one", map[string]any{}); !strings.Contains(body, `"b1"`) {
		t.Fatalf("batch.one query = %s", body)
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "batch.two", map[string]any{}); !strings.Contains(body, `"b2"`) {
		t.Fatalf("batch.two query = %s", body)
	}

	// Partial failure reports succeeded, failed, and remaining count.
	pOk := makeStar(dir, "partial.ok", "ok1")
	pSkip := makeStar(dir, "partial.skip", "skip1")
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, pOk, bad, pSkip); err == nil {
		t.Fatal("expected partial failure error")
	} else {
		for _, want := range []string{"partial.ok", "batch.bad", "已成功 1 个", "剩余 1 个未推送"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("partial failure err missing %q:\n%v", want, err)
			}
		}
	}
	if body := queryRemotePipeline(t, srv.execBase, loadedCfg.OpsToken, "partial.ok", map[string]any{}); !strings.Contains(body, `"ok1"`) {
		t.Fatalf("partial.ok should be loaded: %s", body)
	}
	if _, err := execute(t, "ops", "pipeline", "get", "--config", cfgPath, "partial.skip"); err == nil {
		t.Fatalf("partial.skip should not have been pushed after earlier failure")
	}

	// Push 3 valid files at once.
	out3, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, p1, p2, p3)
	if err != nil || !strings.Contains(out3, "共推送 3 条流水线") {
		t.Fatalf("multi push 3 files: err=%v out=%s", err, out3)
	}

	// Single-file compatibility: --name + -f, positional name + file, single .star, stdin.
	pSingle := makeStar(dir, "single.compat", "s1")
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, "--name", "single.compat", "-f", pSingle); err != nil {
		t.Fatalf("push --name -f: %v", err)
	}
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, "single.compat", pSingle); err != nil {
		t.Fatalf("push name file: %v", err)
	}
	if _, err := execute(t, "ops", "pipeline", "push", "--config", cfgPath, pSingle); err != nil {
		t.Fatalf("push single .star: %v", err)
	}
	stdinSrc, err := os.ReadFile(pSingle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := executeIn(t, string(stdinSrc), "ops", "pipeline", "push", "--config", cfgPath, "--name", "single.compat"); err != nil {
		t.Fatalf("push stdin: %v", err)
	}
}
