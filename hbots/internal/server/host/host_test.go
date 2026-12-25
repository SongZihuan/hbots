package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/localipc"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

func TestDefaultHomeAndOverride(t *testing.T) {
	got, err := ResolveHome("")
	if err != nil {
		t.Fatal(err)
	}
	want, err := DefaultHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("ResolveHome(\"\") = %q, want %q", got, want)
	}
	if !strings.HasSuffix(filepath.ToSlash(got), "/.hbots/server") {
		t.Fatalf("default home = %q, want suffix /.hbots/server", got)
	}

	override := filepath.Join(t.TempDir(), "custom-home")
	got, err = ResolveHome(override)
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(override)
	if err != nil {
		t.Fatal(err)
	}
	if got != abs {
		t.Fatalf("ResolveHome(override) = %q, want %q", got, abs)
	}
}

func TestInitValidateAndConfig(t *testing.T) {
	home := t.TempDir()
	if err := Init(home); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config.yaml")); err != nil {
		t.Fatalf("config.yaml: %v", err)
	}
	if err := Validate(home, ""); err != nil {
		t.Fatalf("validate: %v", err)
	}
	sum, err := ConfigSummary(home, "")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if sum.Workspace == "" || sum.Addr == "" || sum.PipelinesDir == "" {
		t.Fatalf("incomplete config summary: %+v", sum)
	}
	if err := Init(home); err != nil {
		t.Fatalf("second init should be idempotent: %v", err)
	}
}

func TestInitWithTemplateFailClosedAndForce(t *testing.T) {
	// --force without --template fails.
	if _, err := InitWithOptions(t.TempDir(), InitOptions{Force: true}); err == nil {
		t.Fatal("expected error for --force without --template")
	}

	// Unknown template fails without creating home directory.
	unknownHome := filepath.Join(t.TempDir(), "unknown-home")
	if _, err := InitWithOptions(unknownHome, InitOptions{Template: "no-such-tpl"}); err == nil || !strings.Contains(err.Error(), "github-pr-triage") {
		t.Fatalf("unknown template err = %v", err)
	}
	if _, err := os.Stat(unknownHome); !os.IsNotExist(err) {
		t.Fatalf("unknown template should not create home dir: %v", err)
	}

	// Conflict before init completes leaves no half-initialized config.yaml or keys/.
	conflictHome := t.TempDir()
	pipeDir := filepath.Join(conflictHome, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("# keep existing\n")
	conflictFile := filepath.Join(pipeDir, "auth.me.star")
	if err := os.WriteFile(conflictFile, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InitWithOptions(conflictHome, InitOptions{Template: "github-pr-triage"}); err == nil || !strings.Contains(err.Error(), "auth.me.star") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(conflictHome, "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("config.yaml must not be created on template conflict: %v", err)
	}
	if _, err := os.Stat(filepath.Join(conflictHome, "keys")); !os.IsNotExist(err) {
		t.Fatalf("keys/ must not be created on template conflict: %v", err)
	}
	if raw, err := os.ReadFile(conflictFile); err != nil || !bytes.Equal(raw, sentinel) {
		t.Fatalf("conflict file altered: err=%v raw=%q", err, raw)
	}

	// Fresh init with template succeeds and passes Validate.
	freshHome := filepath.Join(t.TempDir(), "fresh")
	res, err := InitWithOptions(freshHome, InitOptions{Template: "github-pr-triage"})
	if err != nil {
		t.Fatalf("InitWithOptions fresh: %v", err)
	}
	if res.Template != "github-pr-triage" || len(res.Files) == 0 {
		t.Fatalf("unexpected InitResult: %+v", res)
	}
	if err := Validate(freshHome, ""); err != nil {
		t.Fatalf("Validate after template init: %v", err)
	}

	// Custom config.yaml is preserved on --force overwrite.
	customCfg := []byte("workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"127.0.0.1:9090\"\n")
	if err := os.WriteFile(filepath.Join(freshHome, "config.yaml"), customCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InitWithOptions(freshHome, InitOptions{Template: "github-pr-triage"}); err == nil {
		t.Fatal("expected second init with template to reject conflicts")
	}
	if _, err := InitWithOptions(freshHome, InitOptions{Template: "github-pr-triage", Force: true}); err != nil {
		t.Fatalf("InitWithOptions --force: %v", err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(freshHome, "config.yaml"))
	if err != nil || !bytes.Equal(gotCfg, customCfg) {
		t.Fatalf("custom config.yaml was modified by --force: err=%v got=%q", err, gotCfg)
	}
}

func TestControlSocketStatusStopAndStaleCleanup(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, home, "") }()

	st := waitRunning(t, home)
	if st.State != "running" || st.PID == 0 || st.Home != home || st.StartedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	if _, err := os.Stat(SocketPath(home)); err != nil {
		t.Fatalf("control.sock: %v", err)
	}

	if err := Run(context.Background(), home, ""); !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("second run err = %v, want ErrAlreadyRunning", err)
	}

	if err := Halt(context.Background(), home); err != nil {
		t.Fatalf("halt: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("server did not stop after /stop")
	}
	if _, err := os.Stat(SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present: %v", err)
	}

	if err := os.WriteFile(SocketPath(home), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- Run(ctx2, home, "") }()
	waitRunning(t, home)
	cancel2()
	select {
	case err := <-errCh2:
		if err != nil {
			t.Fatalf("restart after stale socket: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("restarted server did not stop")
	}
}

func TestProbeStoppedWhenSocketMissing(t *testing.T) {
	home := t.TempDir()
	st, err := Probe(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "stopped" || st.OK {
		t.Fatalf("status = %+v", st)
	}
}

func startHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := Init(home); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func waitRunning(t *testing.T, home string) Status {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		st, err := Probe(context.Background(), home)
		if err == nil && st.State == "running" {
			return st
		}
		last = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("server not running: %v", last)
	return Status{}
}

func TestStatusJSONShape(t *testing.T) {
	raw, err := json.Marshal(Status{OK: true, State: "running", PID: 7, Home: "/tmp/h"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"ok"`, `"state"`, `"pid"`, `"home"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("status json missing %s: %s", key, raw)
		}
	}
}

func TestPairOverControlSocketAndOpsHTTP(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, home, "") }()

	st := waitRunning(t, home)
	baseURL := "http://" + st.Addr

	// --revoke-old without --recover fails immediately.
	if _, err := Pair(context.Background(), home, PairRequest{RevokeOld: true}); err == nil {
		t.Fatal("expected error for --revoke-old without --recover")
	}

	// Bootstrap pairing via control.sock.
	issued, err := Pair(context.Background(), home, PairRequest{})
	if err != nil {
		t.Fatalf("Pair bootstrap: %v", err)
	}
	if issued.Mode != "bootstrap" || len(issued.Code) != 64 {
		t.Fatalf("unexpected pair result: %+v", issued)
	}

	// Ensure pairing code is never written anywhere under home.
	assertNoDiskLeak(t, home, issued.Code)

	// Redeem via POST /v1/ops/pair.
	redeemed, status := postPair(t, baseURL, map[string]any{"code": issued.Code})
	if status != http.StatusOK || redeemed.Token == "" || redeemed.User.Name != "admin" {
		t.Fatalf("ops pair redeem: status=%d resp=%+v", status, redeemed)
	}
	assertNoDiskLeak(t, home, issued.Code)

	// Second redeem of same code fails with 401.
	if _, status := postPair(t, baseURL, map[string]any{"code": issued.Code}); status != http.StatusUnauthorized {
		t.Fatalf("reused code status = %d, want 401", status)
	}

	// Default Pair is now rejected.
	if _, err := Pair(context.Background(), home, PairRequest{}); err == nil || !strings.Contains(err.Error(), "管理员侧的用户创建流程") {
		t.Fatalf("default pair after admin exists err = %v", err)
	}

	// Recover with --revoke-old via control.sock and redeem.
	rec, err := Pair(context.Background(), home, PairRequest{Recover: "admin", RevokeOld: true})
	if err != nil {
		t.Fatalf("Pair recover: %v", err)
	}
	assertNoDiskLeak(t, home, rec.Code)
	recRedeemed, status := postPair(t, baseURL, map[string]any{"code": rec.Code})
	if status != http.StatusOK || recRedeemed.Token == "" || recRedeemed.RevokedOldTokens != 1 {
		t.Fatalf("recover redeem: status=%d resp=%+v", status, recRedeemed)
	}
	assertNoDiskLeak(t, home, rec.Code)

	// Issue another recovery code, stop/restart server, verify in-memory code did not survive restart.
	recBeforeRestart, err := Pair(context.Background(), home, PairRequest{Recover: "admin"})
	if err != nil {
		t.Fatalf("Pair before restart: %v", err)
	}
	if err := Halt(context.Background(), home); err != nil {
		t.Fatalf("halt: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("run: %v", err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- Run(ctx2, home, "") }()
	st2 := waitRunning(t, home)
	if _, status := postPair(t, "http://"+st2.Addr, map[string]any{"code": recBeforeRestart.Code}); status != http.StatusUnauthorized {
		t.Fatalf("code from previous run should not survive restart: status=%d", status)
	}
	cancel2()
	if err := <-errCh2; err != nil {
		t.Fatalf("run2: %v", err)
	}
}

func postPair(t *testing.T, baseURL string, payload map[string]any) (gateway.PairRedeemResponse, int) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(baseURL+"/v1/ops/pair", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out gateway.PairRedeemResponse
	_ = json.Unmarshal(body, &out)
	return out, resp.StatusCode
}

func assertNoDiskLeak(t *testing.T, dir, secret string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSocket != 0 {
			return err
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("secret leaked to %s", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func TestOAuthGrantOverControlSocket(t *testing.T) {
	home := startHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, home, "") }()
	t.Cleanup(func() {
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("run: %v", err)
		}
	})

	st := waitRunning(t, home)
	baseURL := "http://" + st.Addr

	// Bootstrap admin so we can create regular and frozen users via ops HTTP.
	issued, err := Pair(context.Background(), home, PairRequest{})
	if err != nil {
		t.Fatal(err)
	}
	redeemed, status := postPair(t, baseURL, map[string]any{"code": issued.Code})
	if status != http.StatusOK {
		t.Fatalf("pair redeem status = %d", status)
	}
	createUser := func(name string, roles []string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"name": name, "roles": roles})
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/ops/users", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+redeemed.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var u struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&u); err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("create user %s: status=%d err=%v", name, resp.StatusCode, err)
		}
		return u.ID
	}
	aliceID := createUser("alice", []string{"user"})
	bobID := createUser("bob", []string{"user"})
	freezeReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/ops/users/"+bobID+"/freeze", nil)
	freezeReq.Header.Set("Authorization", "Bearer "+redeemed.Token)
	freezeResp, err := http.DefaultClient.Do(freezeReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = freezeResp.Body.Close()
	if freezeResp.StatusCode != http.StatusOK {
		t.Fatalf("freeze status = %d", freezeResp.StatusCode)
	}

	g1, err := OAuthGrant(context.Background(), home, "alice")
	if err != nil {
		t.Fatalf("OAuthGrant(alice): %v", err)
	}
	if len(g1.Code) != 64 || g1.UserID != aliceID || g1.Username != "alice" || g1.ExpiresAt.IsZero() {
		t.Fatalf("unexpected grant: %+v", g1)
	}
	assertNoDiskLeak(t, home, g1.Code)

	g2, err := OAuthGrant(context.Background(), home, aliceID)
	if err != nil || g2.UserID != aliceID || len(g2.Code) != 64 {
		t.Fatalf("OAuthGrant(aliceID) = %+v, err=%v", g2, err)
	}
	assertNoDiskLeak(t, home, g2.Code)

	if _, err := OAuthGrant(context.Background(), home, "admin"); err == nil || !strings.Contains(err.Error(), "管理员") {
		t.Fatalf("admin grant err = %v", err)
	}
	if _, err := OAuthGrant(context.Background(), home, "bob"); err == nil || !strings.Contains(err.Error(), "非活跃") {
		t.Fatalf("frozen grant err = %v", err)
	}
	if _, err := OAuthGrant(context.Background(), home, "missing"); err == nil {
		t.Fatal("missing user grant should fail")
	}
	if _, err := OAuthGrant(context.Background(), home, "   "); err == nil {
		t.Fatal("empty user grant should fail")
	}
}
