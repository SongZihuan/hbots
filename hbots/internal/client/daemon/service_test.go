package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
	"github.com/SongZihuan/hbots/hbots/internal/localipc"
)

func shortSocketPath(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hbd-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestServicePollUnreadCursorAndRestart(t *testing.T) {
	t.Parallel()
	const tok = "hbots_secret_user_token_97"
	var pullCalls atomic.Int32
	var mu sync.Mutex
	items := []InboxItem{
		{Seq: 3, Kind: "notice", Payload: map[string]any{"title": "第三条", "body": "内容3"}, Read: false},
		{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "已读消息", "body": "忽略"}, Read: true},
		{Seq: 2, Kind: "pr_release_approval", Payload: map[string]any{"repo": "acme/app", "pr_number": 97, "summary": "待审批"}, Read: false},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Header.Get("Authorization") != "Bearer "+tok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Pipeline string         `json:"pipeline"`
			Inputs   map[string]any `json:"inputs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Pipeline != DefaultPipeline {
			http.Error(w, "unknown pipeline", http.StatusNotFound)
			return
		}
		pullCalls.Add(1)
		mu.Lock()
		snap := append([]InboxItem(nil), items...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{"messages": snap},
		})
	}))
	defer srv.Close()

	stateDir := filepath.Join(t.TempDir(), ".hbots")
	statePath := filepath.Join(stateDir, "daemon-state.json")
	sockPath := shortSocketPath(t, "daemon.sock")
	notifier := &fakeNotifier{}
	var stderr bytes.Buffer

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunService(ctx, ServiceOptions{
			Puller:     &HTTPInboxClient{API: httpapi.New(httpapi.Config{BaseURL: srv.URL, Token: tok}), Token: tok},
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			ServerURL:  srv.URL,
			Token:      tok,
			Interval:   20 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()

	scope := CursorScopeKey(srv.URL, tok)
	waitUntil(t, 3*time.Second, "initial unread notifications", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, scope)
		return err == nil && st.State == "running" && st.Cursor == 3
	})

	notes := notifier.snapshot()
	if len(notes) != 2 {
		t.Fatalf("notifications = %+v, want 2 unread items in seq order", notes)
	}
	if !strings.Contains(notes[0].Title, "acme/app #97") || !strings.Contains(notes[0].Body, "待审批") {
		t.Fatalf("unexpected first note (seq 2): %+v", notes[0])
	}
	if !strings.Contains(notes[1].Title, "第三条") || notes[1].Body != "内容3" {
		t.Fatalf("unexpected second note (seq 3): %+v", notes[1])
	}

	// Verify 0600 permissions on state & socket, 0700 on .hbots dir.
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("state perm = %v err=%v, want 0600", info, err)
		}
		if dinfo, err := os.Stat(stateDir); err != nil || dinfo.Mode().Perm() != 0o700 {
			t.Fatalf("state dir perm = %v err=%v, want 0700", dinfo, err)
		}
		if sinfo, err := os.Stat(sockPath); err != nil || sinfo.Mode().Perm() != 0o600 {
			t.Fatalf("socket perm = %v err=%v, want 0600", sinfo, err)
		}
	}

	// Verify /status and /test IPC controls.
	st, err := Probe(context.Background(), sockPath, statePath, scope)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !st.OK || st.State != "running" || st.PID != os.Getpid() || st.Cursor != 3 || st.LastPollAt.IsZero() || st.LastError != "" {
		t.Fatalf("unexpected running status: %+v", st)
	}

	testRes, err := SendTest(context.Background(), sockPath, TestRequest{Title: "自定义测试", Body: "测试正文"})
	if err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if !testRes.OK || testRes.Title != "自定义测试" || testRes.Body != "测试正文" {
		t.Fatalf("unexpected test result: %+v", testRes)
	}
	if len(notifier.snapshot()) != 3 {
		t.Fatalf("expected 3 notifications after /test, got %d", len(notifier.snapshot()))
	}

	// Stop gracefully via IPC and verify socket removal.
	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunService returned %v after Stop", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunService did not exit after Stop")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected daemon.sock removed after stop, got err=%v", err)
	}

	stoppedSt, err := Probe(context.Background(), sockPath, statePath, scope)
	if err != nil {
		t.Fatalf("Probe after stop: %v", err)
	}
	if stoppedSt.State != "stopped" || stoppedSt.Cursor != 3 {
		t.Fatalf("unexpected stopped status: %+v", stoppedSt)
	}

	// Restart with same state file + 1 new item -> only seq 4 should notify.
	mu.Lock()
	items = append(items, InboxItem{Seq: 4, Kind: "notice", Payload: map[string]any{"title": "第四条", "body": "重启后新消息"}, Read: false})
	mu.Unlock()
	notifier2 := &fakeNotifier{}
	done2 := make(chan error, 1)
	go func() {
		done2 <- RunService(ctx, ServiceOptions{
			Puller:     &HTTPInboxClient{API: httpapi.New(httpapi.Config{BaseURL: srv.URL, Token: tok}), Token: tok},
			Notifier:   notifier2,
			SocketPath: sockPath,
			StatePath:  statePath,
			ServerURL:  srv.URL,
			Token:      tok,
			Interval:   20 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()
	waitUntil(t, 3*time.Second, "restart cursor 4", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, scope)
		return err == nil && st.Cursor == 4
	})
	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop 2: %v", err)
	}
	if err := <-done2; err != nil {
		t.Fatalf("RunService 2 returned %v", err)
	}
	notes2 := notifier2.snapshot()
	if len(notes2) != 1 || !strings.Contains(notes2[0].Title, "第四条") {
		t.Fatalf("after restart expected only seq 4, got %+v", notes2)
	}
}

type funcInboxClient func(ctx context.Context, sinceSeq int64) ([]InboxItem, error)

func (f funcInboxClient) PullUnread(ctx context.Context, sinceSeq int64) ([]InboxItem, error) {
	return f(ctx, sinceSeq)
}

func TestServiceNotifyFailureAndNetworkErrorDoNotAdvanceCursor(t *testing.T) {
	t.Parallel()
	const secretTok = "tok_do_not_expose_in_status"
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	sockPath := shortSocketPath(t, "retry.sock")

	var pollNum atomic.Int32
	notifier := &fakeNotifier{
		failFor: map[string]error{"第二条": errors.New("desktop notification busy")},
	}
	puller := funcInboxClient(func(_ context.Context, _ int64) ([]InboxItem, error) {
		n := pollNum.Add(1)
		if n == 1 {
			return nil, errors.New("dial error with token " + secretTok)
		}
		if n >= 3 {
			notifier.mu.Lock()
			delete(notifier.failFor, "第二条")
			notifier.mu.Unlock()
		}
		return []InboxItem{
			{Seq: 10, Kind: "notice", Payload: map[string]any{"title": "第一条", "body": "ok1"}},
			{Seq: 11, Kind: "notice", Payload: map[string]any{"title": "第二条", "body": "flaky"}},
			{Seq: 12, Kind: "notice", Payload: map[string]any{"title": "第三条", "body": "after-flaky"}},
		}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunService(ctx, ServiceOptions{
			Puller:     puller,
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			Token:      secretTok,
			Interval:   35 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()

	// Wait for round 1 error or round 2 partial cursor=10, then round 3 recovery to cursor=12.
	scope := CursorScopeKey("", secretTok)
	waitUntil(t, 4*time.Second, "recovery to cursor 12", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, scope)
		return err == nil && st.State == "running" && st.Cursor == 12 && st.LastError == ""
	})

	if strings.Contains(stderr.String(), secretTok) {
		t.Fatalf("stderr leaked token:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "<redacted>") || !strings.Contains(stderr.String(), "发送通知失败 (seq=11)") {
		t.Fatalf("expected redacted network error and seq=11 notify error in stderr, got:\n%s", stderr.String())
	}

	notes := notifier.snapshot()
	if len(notes) != 3 {
		t.Fatalf("notifications = %+v, want exactly 3 in order (10, 11, 12)", notes)
	}
	if notes[0].Body != "ok1" || notes[1].Body != "flaky" || notes[2].Body != "after-flaky" {
		t.Fatalf("unexpected notification order (cursor must not skip seq 11): %+v", notes)
	}

	saved, err := LoadCursor(statePath, scope)
	if err != nil || saved != 12 {
		t.Fatalf("saved cursor = %d err=%v, want 12", saved, err)
	}

	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}
}

func TestServiceNotifyFailureKeepsCursorUnchangedOnDisk(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	sockPath := shortSocketPath(t, "fail.sock")

	notifier := &fakeNotifier{failFor: map[string]error{"boom": errors.New("toast failed")}}
	puller := funcInboxClient(func(_ context.Context, _ int64) ([]InboxItem, error) {
		return []InboxItem{
			{Seq: 5, Kind: "notice", Payload: map[string]any{"title": "boom", "body": "must not advance"}},
			{Seq: 6, Kind: "notice", Payload: map[string]any{"title": "later", "body": "must wait"}},
		}, nil
	})

	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			Puller:     puller,
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			Interval:   time.Hour,
			Stderr:     &bytes.Buffer{},
		})
	}()

	waitUntil(t, 3*time.Second, "last_error recorded", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && strings.Contains(st.LastError, "toast failed")
	})

	st, err := Probe(context.Background(), sockPath, statePath, "")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if st.Cursor != 0 {
		t.Fatalf("cursor = %d, want 0 when notification failed", st.Cursor)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("state file should not be written on failed notify, err=%v", err)
	}
	if len(notifier.snapshot()) != 0 {
		t.Fatalf("expected 0 successful notifications, got %+v", notifier.snapshot())
	}

	// Verify /test also propagates notifier failure.
	if _, err := SendTest(context.Background(), sockPath, TestRequest{Title: "boom", Body: "fail"}); err == nil {
		t.Fatal("expected /test to return error when notifier fails")
	}

	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}
}

func TestServiceSingleInstanceAndStaleSocketRecovery(t *testing.T) {
	t.Parallel()
	sockPath := shortSocketPath(t, "single.sock")
	statePath := filepath.Join(t.TempDir(), "state.json")

	// Simulate an abnormal exit leaving behind a dead Unix socket file.
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("create stale unix socket: %v", err)
	}
	_ = ln.Close()
	// Ensure a stale file exists at sockPath even if Close unlinked it on this OS.
	if _, err := os.Stat(sockPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(sockPath, []byte("stale"), 0o600); err != nil {
			t.Fatalf("write stale socket marker: %v", err)
		}
	}

	puller := funcInboxClient(func(_ context.Context, _ int64) ([]InboxItem, error) { return nil, nil })
	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			Puller:     puller,
			Notifier:   &fakeNotifier{},
			SocketPath: sockPath,
			StatePath:  statePath,
			Interval:   time.Hour,
			Stderr:     &bytes.Buffer{},
		})
	}()

	waitUntil(t, 3*time.Second, "daemon recovered stale socket", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running"
	})

	// Second start on the same socket must be rejected with ErrAlreadyRunning.
	err = RunService(context.Background(), ServiceOptions{
		Puller:     puller,
		Notifier:   &fakeNotifier{},
		SocketPath: sockPath,
		StatePath:  statePath,
		Interval:   time.Hour,
		Stderr:     &bytes.Buffer{},
	})
	if !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("second RunService err = %v, want localipc.ErrAlreadyRunning", err)
	}

	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}
}

func TestInstallAutostartAllPlatforms(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	// macOS launchd LaunchAgent
	macRes, err := InstallAutostart(context.Background(), AutostartSpec{
		GOOS:       "darwin",
		HomeDir:    home,
		Executable: "/usr/local/bin/hbots",
		ConfigPath: filepath.Join(home, ".hbots", "config & prod.yaml"),
		Interval:   30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("darwin install: %v", err)
	}
	wantMacPath := filepath.Join(home, "Library", "LaunchAgents", LaunchAgentLabel+".plist")
	if macRes.Path != wantMacPath || macRes.Kind != "launchd" {
		t.Fatalf("unexpected darwin result: %+v", macRes)
	}
	macBytes, err := os.ReadFile(macRes.Path)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	if err := xml.Unmarshal(macBytes, new(any)); err != nil {
		t.Fatalf("darwin plist is not valid XML: %v\n%s", err, macBytes)
	}
	for _, want := range []string{
		LaunchAgentLabel, "client", "daemon", "start", "--foreground", "--interval", "30s",
		"<key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>",
		"LimitLoadToSessionType", "Aqua", "config &amp; prod.yaml",
	} {
		if !strings.Contains(string(macBytes), want) {
			t.Fatalf("darwin plist missing %q:\n%s", want, macBytes)
		}
	}
	if strings.Contains(string(macBytes), "<key>KeepAlive</key>\n  <true/>") {
		t.Fatalf("darwin plist must not unconditionally KeepAlive=true:\n%s", macBytes)
	}

	// Linux systemd --user
	linuxRes, err := InstallAutostart(context.Background(), AutostartSpec{
		GOOS:       "linux",
		HomeDir:    home,
		Executable: "/opt/my apps/hbots",
		Interval:   DefaultInterval,
		To:         "role:ops",
	}, nil)
	if err != nil {
		t.Fatalf("linux install: %v", err)
	}
	wantLinuxPath := filepath.Join(home, ".config", "systemd", "user", SystemdUnitName)
	if linuxRes.Path != wantLinuxPath || linuxRes.Kind != "systemd-user" {
		t.Fatalf("unexpected linux result: %+v", linuxRes)
	}
	linuxBytes, err := os.ReadFile(linuxRes.Path)
	if err != nil {
		t.Fatalf("read systemd unit: %v", err)
	}
	for _, want := range []string{`ExecStart="/opt/my apps/hbots" client daemon start --foreground --to role:ops`, "WantedBy=default.target", "Restart=on-failure"} {
		if !strings.Contains(string(linuxBytes), want) {
			t.Fatalf("linux unit missing %q:\n%s", want, linuxBytes)
		}
	}

	// Windows Scheduled Task (LogonTrigger + InteractiveToken, never Session 0 service)
	var gotCmd string
	var gotArgs []string
	winRes, err := InstallAutostart(context.Background(), AutostartSpec{
		GOOS:       "windows",
		HomeDir:    home,
		Executable: `C:\Program Files\HBots\hbots.exe`,
		ConfigPath: `C:\Users\alice\.hbots\config.yaml`,
	}, func(_ context.Context, name string, args ...string) error {
		gotCmd = name
		gotArgs = append([]string(nil), args...)
		return nil
	})
	if err != nil {
		t.Fatalf("windows install: %v", err)
	}
	if winRes.Kind != "windows-scheduled-task" || !winRes.Registered {
		t.Fatalf("unexpected windows result: %+v", winRes)
	}
	if gotCmd != "schtasks" || len(gotArgs) < 6 || gotArgs[0] != "/Create" || gotArgs[2] != WindowsTaskName || gotArgs[4] != winRes.Path {
		t.Fatalf("unexpected schtasks invocation: %s %q", gotCmd, gotArgs)
	}
	winBytes, err := os.ReadFile(winRes.Path)
	if err != nil {
		t.Fatalf("read windows task xml: %v", err)
	}
	if err := xml.Unmarshal(winBytes, new(any)); err != nil {
		t.Fatalf("windows task XML invalid: %v\n%s", err, winBytes)
	}
	for _, want := range []string{"<LogonTrigger>", "<LogonType>InteractiveToken</LogonType>", "<Hidden>true</Hidden>", "hbots.exe", "client daemon start"} {
		if !strings.Contains(string(winBytes), want) {
			t.Fatalf("windows task XML missing %q:\n%s", want, winBytes)
		}
	}
	if strings.Contains(string(winBytes), "--foreground") {
		t.Fatalf("windows task XML must not pass --foreground:\n%s", winBytes)
	}

	// Unsupported OS rejected.
	if _, err := RenderAutostart(AutostartSpec{GOOS: "plan9", HomeDir: home, Executable: "/bin/hbots"}); err == nil {
		t.Fatal("expected unsupported OS error")
	}
}

func TestLoadCursorAndFormatInboxItem(t *testing.T) {
	t.Parallel()
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCursor(bad, "scope"); err == nil {
		t.Fatal("expected corrupt cursor JSON error")
	}
	neg := filepath.Join(t.TempDir(), "neg.json")
	if err := os.WriteFile(neg, []byte(`{"client_cursors":{"scope":-1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCursor(neg, "scope"); err == nil {
		t.Fatal("expected negative cursor error")
	}
	if err := SaveCursor(filepath.Join(t.TempDir(), "neg-save.json"), "scope", -2); err == nil {
		t.Fatal("expected negative cursor save error")
	}

	title, body := FormatInboxItem(InboxItem{Seq: 7, Kind: "alert", Payload: map[string]any{"subject": "Disk\x00Full", "message": "95%\x00used"}})
	if title != "HBots: DiskFull" || body != "95%used" {
		t.Fatalf("FormatInboxItem = (%q, %q)", title, body)
	}
	title2, body2 := FormatInboxItem(InboxItem{Seq: 8, Kind: "cron"})
	if title2 != "HBots 通知（cron）" || body2 != "#8 cron" {
		t.Fatalf("FormatInboxItem fallback = (%q, %q)", title2, body2)
	}
}

func TestDaemonStateCoexistsWithLegacyEntriesAndScopes(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), ".hbots")
	statePath := filepath.Join(stateDir, "daemon-state.json")

	// Seed with legacy `hbots daemon` dedup state and an unknown top-level field.
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyTS := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	seed := `{
  "msg-legacy-1": "2026-06-01T12:00:00Z",
  "custom_extra": {"keep": true}
}
`
	if err := os.WriteFile(statePath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	const (
		tokA = "hbots_plaintext_secret_token_alpha"
		tokB = "hbots_plaintext_secret_token_beta"
		url1 = "https://srv1.example.com"
		url2 = "https://srv2.example.com"
	)
	scope1A := CursorScopeKey(url1, tokA)
	scope1B := CursorScopeKey(url1, tokB)
	scope2A := CursorScopeKey(url2, tokA)
	if scope1A == scope1B || scope1A == scope2A || scope1B == scope2A {
		t.Fatalf("expected distinct scope keys, got %q, %q, %q", scope1A, scope1B, scope2A)
	}
	if scope1A != CursorScopeKey(url1+"/", tokA) {
		t.Fatal("trailing slash should normalize to same scope key")
	}

	if err := SaveCursor(statePath, scope1A, 42); err != nil {
		t.Fatalf("SaveCursor scope1A: %v", err)
	}
	if err := SaveCursor(statePath, scope2A, 7); err != nil {
		t.Fatalf("SaveCursor scope2A: %v", err)
	}

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	if strings.Contains(string(raw), tokA) || strings.Contains(string(raw), tokB) {
		t.Fatalf("daemon-state.json must never contain plaintext token:\n%s", raw)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if _, ok := top["msg-legacy-1"]; !ok {
		t.Fatalf("legacy dedup entry overwritten:\n%s", raw)
	}
	if _, ok := top["custom_extra"]; !ok {
		t.Fatalf("unknown top-level key overwritten:\n%s", raw)
	}
	if _, ok := top[clientCursorsKey]; !ok {
		t.Fatalf("missing client_cursors namespace:\n%s", raw)
	}

	if got, err := LoadCursor(statePath, scope1A); err != nil || got != 42 {
		t.Fatalf("LoadCursor(scope1A) = %d, %v; want 42", got, err)
	}
	if got, err := LoadCursor(statePath, scope2A); err != nil || got != 7 {
		t.Fatalf("LoadCursor(scope2A) = %d, %v; want 7", got, err)
	}
	if got, err := LoadCursor(statePath, scope1B); err != nil || got != 0 {
		t.Fatalf("LoadCursor(scope1B) = %d, %v; want 0", got, err)
	}

	// Verify legacy StateStore can still read & save alongside client_cursors without clobbering it.
	legacyOnlyPath := filepath.Join(t.TempDir(), "legacy-coexist.json")
	store, err := LoadState(legacyOnlyPath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	store.Mark("msg-legacy-1", legacyTS)
	if err := store.Save(); err != nil {
		t.Fatalf("legacy Save 1: %v", err)
	}
	if err := SaveCursor(legacyOnlyPath, scope1A, 99); err != nil {
		t.Fatalf("SaveCursor on legacy file: %v", err)
	}
	store2, err := LoadState(legacyOnlyPath)
	if err != nil {
		t.Fatalf("legacy LoadState after SaveCursor: %v", err)
	}
	if !store2.Has("msg-legacy-1") {
		t.Fatal("legacy StateStore lost msg-legacy-1")
	}
	store2.Mark("msg-legacy-2", legacyTS.Add(time.Minute))
	if err := store2.Save(); err != nil {
		t.Fatalf("legacy Save 2: %v", err)
	}
	if got, err := LoadCursor(legacyOnlyPath, scope1A); err != nil || got != 99 {
		t.Fatalf("client cursor lost after legacy Save: got %d err=%v, want 99", got, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("state perm = %v err=%v, want 0600", info, err)
		}
	}
}

func TestRenderAutostartPreservesSymlinkAndResolvesRelativeExecutable(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	realDir := filepath.Join(work, "cellar", "1.2.3", "bin")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realBin := filepath.Join(realDir, "hbots")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantReal, err := filepath.EvalSymlinks(realBin)
	if err != nil {
		t.Fatalf("EvalSymlinks realBin: %v", err)
	}

	linkDir := filepath.Join(work, "bin")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(linkDir, "hbots")
	if err := os.Symlink(realBin, linkPath); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	// Relative path to non-existent binary resolves to cleaned absolute path.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	relMissing := filepath.Join(".", "missing-bin", "..", "missing-bin", "hbots")
	wantAbsMissing, err := filepath.Abs(relMissing)
	if err != nil {
		t.Fatal(err)
	}
	wantAbsMissing = filepath.Clean(wantAbsMissing)
	resMissing, err := RenderAutostart(AutostartSpec{
		GOOS:       "darwin",
		HomeDir:    home,
		Executable: relMissing,
	})
	if err != nil {
		t.Fatalf("RenderAutostart relative missing: %v", err)
	}
	if !strings.Contains(resMissing.Content, "<string>"+xmlEscape(wantAbsMissing)+"</string>") {
		t.Fatalf("expected absolute path %q in plist:\n%s", wantAbsMissing, resMissing.Content)
	}

	// Relative symlink preserves the cleaned absolute symlink path instead of dereferencing to versioned target.
	relLink := filepath.Join(".", "bin", "..", "bin", "hbots")
	wantRelLink, err := filepath.Abs(relLink)
	if err != nil {
		t.Fatal(err)
	}
	wantRelLink = filepath.Clean(wantRelLink)
	origExe := executablePath
	executablePath = func() (string, error) { return relLink, nil }
	t.Cleanup(func() { executablePath = origExe })

	resLink, err := RenderAutostart(AutostartSpec{
		GOOS:    "linux",
		HomeDir: home,
	})
	if err != nil {
		t.Fatalf("RenderAutostart symlink executable: %v", err)
	}
	if !strings.Contains(resLink.Content, "ExecStart="+wantRelLink+" ") {
		t.Fatalf("expected preserved symlink path %q in systemd unit:\n%s", wantRelLink, resLink.Content)
	}
	if strings.Contains(resLink.Content, "cellar") || strings.Contains(resLink.Content, wantReal) {
		t.Fatalf("autostart must not expand executable symlink to versioned target %q:\n%s", wantReal, resLink.Content)
	}

	// Explicit absolute symlink path is cleaned and preserved without EvalSymlinks.
	uncleanAbsLink := filepath.Join(work, "bin", ".", "..", "bin", "hbots")
	wantAbsLink := filepath.Clean(linkPath)
	resAbsLink, err := RenderAutostart(AutostartSpec{
		GOOS:       "darwin",
		HomeDir:    home,
		Executable: uncleanAbsLink,
	})
	if err != nil {
		t.Fatalf("RenderAutostart absolute symlink: %v", err)
	}
	if !strings.Contains(resAbsLink.Content, "<string>"+xmlEscape(wantAbsLink)+"</string>") {
		t.Fatalf("expected preserved absolute symlink %q in plist:\n%s", wantAbsLink, resAbsLink.Content)
	}
	if strings.Contains(resAbsLink.Content, "cellar") || strings.Contains(resAbsLink.Content, wantReal) {
		t.Fatalf("plist must not expand executable symlink to versioned target %q:\n%s", wantReal, resAbsLink.Content)
	}
}

func TestServiceReloadsCredentialsLogoutAndScopedCursorSwitch(t *testing.T) {
	t.Parallel()
	const (
		tokA = "hbots_tok_user_alpha_secret"
		tokB = "hbots_tok_user_beta_secret"
	)

	var (
		srv1CallsA atomic.Int32
		srv1BlockA atomic.Bool
	)
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + tokA:
			srv1CallsA.Add(1)
			msgs := []InboxItem{
				{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "A1", "body": "srv1-a1"}},
				{Seq: 2, Kind: "notice", Payload: map[string]any{"title": "A2", "body": "srv1-a2"}},
			}
			if srv1BlockA.Load() {
				msgs = append(msgs, InboxItem{Seq: 3, Kind: "notice", Payload: map[string]any{"title": "A3", "body": "srv1-a3"}})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": map[string]any{"messages": msgs}})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tokB {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{
				"messages": []InboxItem{
					{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "B1", "body": "srv2-b1"}},
				},
			},
		})
	}))
	defer srv2.Close()

	var credMu sync.Mutex
	curURL, curTok := srv1.URL, tokA
	var curErr error

	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	sockPath := shortSocketPath(t, "cred-reload.sock")
	notifier := &fakeNotifier{}
	var stderr bytes.Buffer

	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			PullerFactory: func(sURL, tok string) InboxClient {
				return &HTTPInboxClient{API: httpapi.New(httpapi.Config{BaseURL: sURL, Token: tok}), Token: tok}
			},
			CredentialResolver: func() (string, string, error) {
				credMu.Lock()
				defer credMu.Unlock()
				return curURL, curTok, curErr
			},
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			Interval:   20 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()

	// Phase 1: User A on srv1 receives seq 1 & 2.
	waitUntil(t, 3*time.Second, "user A cursor 2", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.Cursor == 2 && st.ServerURL == srv1.URL
	})

	// Phase 2: Simulate logout -> daemon stops polling srv1 with old token A and records error.
	credMu.Lock()
	curTok = ""
	curErr = errors.New("未登录或缺少用户凭据")
	credMu.Unlock()
	srv1BlockA.Store(true)

	waitUntil(t, 3*time.Second, "logout error recorded", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && strings.Contains(st.LastError, "未登录") && st.Cursor == 0
	})
	callsAfterLogout := srv1CallsA.Load()
	time.Sleep(70 * time.Millisecond)
	if srv1CallsA.Load() != callsAfterLogout {
		t.Fatalf("daemon kept polling old user A after logout: before=%d after=%d", callsAfterLogout, srv1CallsA.Load())
	}
	for _, n := range notifier.snapshot() {
		if strings.Contains(n.Title, "A3") {
			t.Fatalf("daemon must not notify old user A3 while logged out: %+v", notifier.snapshot())
		}
	}

	// Phase 3: Switch to User B on srv2 -> cursor starts at 0 in a separate bucket, so seq 1 is notified!
	credMu.Lock()
	curURL, curTok, curErr = srv2.URL, tokB, nil
	credMu.Unlock()

	waitUntil(t, 3*time.Second, "user B on srv2 cursor 1", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.ServerURL == srv2.URL && st.Cursor == 1 && st.LastError == ""
	})

	// Phase 4: Switch back to User A on srv1 -> resumes at cursor 2 and notifies only seq 3 (not 1 & 2).
	credMu.Lock()
	curURL, curTok, curErr = srv1.URL, tokA, nil
	credMu.Unlock()

	waitUntil(t, 3*time.Second, "user A resumed to cursor 3", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.ServerURL == srv1.URL && st.Cursor == 3 && st.LastError == ""
	})

	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}

	notes := notifier.snapshot()
	if len(notes) != 4 {
		t.Fatalf("expected 4 notifications (A1, A2, B1, A3), got %+v", notes)
	}
	wantBodies := []string{"srv1-a1", "srv1-a2", "srv2-b1", "srv1-a3"}
	for i, want := range wantBodies {
		if notes[i].Body != want {
			t.Fatalf("note[%d] = %+v, want body %q", i, notes[i], want)
		}
	}

	// Verify state file has separate buckets and zero plaintext tokens.
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if strings.Contains(string(raw), tokA) || strings.Contains(string(raw), tokB) {
		t.Fatalf("state file leaked plaintext token:\n%s", raw)
	}
	if got, err := LoadCursor(statePath, CursorScopeKey(srv1.URL, tokA)); err != nil || got != 3 {
		t.Fatalf("scope(srv1, tokA) = %d, %v; want 3", got, err)
	}
	if got, err := LoadCursor(statePath, CursorScopeKey(srv2.URL, tokB)); err != nil || got != 1 {
		t.Fatalf("scope(srv2, tokB) = %d, %v; want 1", got, err)
	}
}

func TestServiceLoadsCursorAfterInstanceLock(t *testing.T) {
	t.Parallel()
	sockPath := shortSocketPath(t, "lock-order.sock")
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")

	// Write corrupt JSON to statePath while another instance already holds the socket lock.
	if err := os.WriteFile(statePath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	holder, err := localipc.Listen(localipc.Options{SocketPath: sockPath})
	if err != nil {
		t.Fatalf("holder Listen: %v", err)
	}
	defer func() { _ = holder.Close() }()

	puller := funcInboxClient(func(_ context.Context, _ int64) ([]InboxItem, error) { return nil, nil })
	err = RunService(context.Background(), ServiceOptions{
		Puller:     puller,
		Notifier:   &fakeNotifier{},
		SocketPath: sockPath,
		StatePath:  statePath,
		Interval:   time.Hour,
		Stderr:     &bytes.Buffer{},
	})
	if !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning before touching state file, got %v", err)
	}

	// Once lock is released, RunService acquires lock, sees corrupt state, returns error AND cleans up lock/socket.
	if err := holder.Close(); err != nil {
		t.Fatalf("holder Close: %v", err)
	}
	err = RunService(context.Background(), ServiceOptions{
		Puller:     puller,
		Notifier:   &fakeNotifier{},
		SocketPath: sockPath,
		StatePath:  statePath,
		Interval:   time.Hour,
		Stderr:     &bytes.Buffer{},
	})
	if err == nil || errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("expected cursor parse error after acquiring lock, got %v", err)
	}
	if _, statErr := os.Stat(sockPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected socket cleaned up after post-lock cursor load error, got %v", statErr)
	}

	// After fixing statePath, a new instance can acquire lock cleanly and read the updated cursor.
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove corrupt state: %v", err)
	}
	scope := CursorScopeKey("https://example.com", "tok")
	if err := SaveCursor(statePath, scope, 5); err != nil {
		t.Fatalf("SaveCursor: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			Puller:     puller,
			Notifier:   &fakeNotifier{},
			SocketPath: sockPath,
			StatePath:  statePath,
			ServerURL:  "https://example.com",
			Token:      "tok",
			Interval:   time.Hour,
			Stderr:     &bytes.Buffer{},
		})
	}()
	waitUntil(t, 3*time.Second, "recovered daemon running with cursor 5", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, scope)
		return err == nil && st.State == "running" && st.Cursor == 5
	})
	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}
}

type funcNotifier func(ctx context.Context, title, body string) error

func (f funcNotifier) Notify(ctx context.Context, title, body string) error {
	return f(ctx, title, body)
}

func TestSaveCursorContextHonorsCancellation(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	scope := CursorScopeKey("https://example.com", "tok")

	lock, err := acquireFileLock(context.Background(), statePath+".lock", time.Second)
	if err != nil {
		t.Fatalf("acquireFileLock: %v", err)
	}
	unlocked := false
	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := SaveCursorContext(canceledCtx, statePath, scope, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("SaveCursorContext(canceled) err = %v, want context.Canceled", err)
	}

	timeoutCtx, timeoutCancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer timeoutCancel()
	start := time.Now()
	err = SaveCursorContext(timeoutCtx, statePath, scope, 11)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("SaveCursorContext(timeout) err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("SaveCursorContext(timeout) took too long: %v", elapsed)
	}

	if err := lock.Unlock(); err != nil {
		t.Fatalf("lock.Unlock: %v", err)
	}
	unlocked = true

	if err := SaveCursorContext(context.Background(), statePath, scope, 17); err != nil {
		t.Fatalf("SaveCursorContext after unlock: %v", err)
	}
	if got, err := LoadCursor(statePath, scope); err != nil || got != 17 {
		t.Fatalf("LoadCursor = %d, %v; want 17", got, err)
	}
}

func TestServiceShutdownWaitsForInFlightCursorSave(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	sockPath := shortSocketPath(t, "flush-ok.sock")
	scope := CursorScopeKey("https://example.com", "tok")

	lock, err := acquireFileLock(context.Background(), statePath+".lock", time.Second)
	if err != nil {
		t.Fatalf("acquireFileLock: %v", err)
	}
	unlocked := false
	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	notified := make(chan struct{}, 1)
	var notifyCount atomic.Int32
	notifier := funcNotifier(func(_ context.Context, _, _ string) error {
		if notifyCount.Add(1) == 1 {
			notified <- struct{}{}
		}
		return nil
	})
	puller := funcInboxClient(func(_ context.Context, _ int64) ([]InboxItem, error) {
		return []InboxItem{
			{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "first", "body": "one"}},
			{Seq: 2, Kind: "notice", Payload: map[string]any{"title": "second", "body": "two"}},
		}, nil
	})

	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			Puller:     puller,
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			ServerURL:  "https://example.com",
			Token:      "tok",
			Interval:   time.Hour,
			Stderr:     &bytes.Buffer{},
		})
	}()

	select {
	case <-notified:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first notification")
	}

	stopErr := make(chan error, 1)
	go func() {
		stopErr <- Stop(context.Background(), sockPath)
	}()

	// Hold the state lock briefly while shutdown is in progress, then release it
	// within the flush window so the already-delivered notification commits its cursor.
	time.Sleep(150 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("RunService exited prematurely before state lock released (err=%v)", err)
	default:
	}

	if err := lock.Unlock(); err != nil {
		t.Fatalf("lock.Unlock: %v", err)
	}
	unlocked = true

	if err := <-stopErr; err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}

	if got, err := LoadCursor(statePath, scope); err != nil || got != 1 {
		t.Fatalf("saved cursor after graceful shutdown = %d, %v; want 1", got, err)
	}
	if got := notifyCount.Load(); got != 1 {
		t.Fatalf("notifyCount = %d, want 1 (shutdown must not deliver seq 2)", got)
	}
}

func TestServiceShutdownCancelsStuckCursorLockWait(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	sockPath := shortSocketPath(t, "flush-cancel.sock")

	lock, err := acquireFileLock(context.Background(), statePath+".lock", time.Second)
	if err != nil {
		t.Fatalf("acquireFileLock: %v", err)
	}
	defer func() { _ = lock.Unlock() }()

	notified := make(chan struct{}, 1)
	notifier := funcNotifier(func(_ context.Context, _, _ string) error {
		select {
		case notified <- struct{}{}:
		default:
		}
		return nil
	})
	puller := funcInboxClient(func(_ context.Context, _ int64) ([]InboxItem, error) {
		return []InboxItem{
			{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "stuck", "body": "lock held"}},
		}, nil
	})

	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			Puller:     puller,
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			ServerURL:  "https://example.com",
			Token:      "tok",
			Interval:   time.Hour,
			Stderr:     &stderr,
		})
	}()

	select {
	case <-notified:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for notification")
	}

	start := time.Now()
	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunService returned %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("RunService did not exit within bounded cursor flush timeout")
	}
	if elapsed := time.Since(start); elapsed >= 4*time.Second {
		t.Fatalf("shutdown took %v, expected bounded cancellation before localipc timeout", elapsed)
	}
	if !strings.Contains(stderr.String(), "写入游标失败 (seq=1)") || !strings.Contains(stderr.String(), context.Canceled.Error()) {
		t.Fatalf("expected canceled cursor save error in stderr, got:\n%s", stderr.String())
	}
}

func TestServiceHotReloadsFromAuthFailureAndURLSwitch(t *testing.T) {
	// Not parallel because config.ResolveClient reads process env vars cleared via t.Setenv.
	for _, k := range []string{"HBOTS_CONFIG", "HBOTS_URL", "BOTGATE_URL", "HBOTS_TOKEN", "BOTGATE_TOKEN"} {
		t.Setenv(k, "")
	}

	const (
		oldTok  = "hbots_old_revoked_token_001"
		newTok1 = "hbots_valid_token_srv1_002"
		newTok2 = "hbots_valid_token_srv2_003"
	)

	var srv1AuthFailures atomic.Int32
	var srv1OKCalls atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + oldTok:
			n := srv1AuthFailures.Add(1)
			if n == 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			} else {
				http.Error(w, "forbidden", http.StatusForbidden)
			}
			return
		case "Bearer " + newTok1:
			srv1OKCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{
					"messages": []InboxItem{
						{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "服务1消息", "body": "srv1-ok"}},
					},
				},
			})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+newTok2 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": map[string]any{
				"messages": []InboxItem{
					{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "服务2消息", "body": "srv2-ok"}},
				},
			},
		})
	}))
	defer srv2.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, ".hbots", "config.yaml")
	statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")
	sockPath := shortSocketPath(t, "hot-reload.sock")

	// Start with config file containing gateway_url but NO access_token.
	if err := config.Save(cfgPath, config.Config{GatewayURL: srv1.URL}); err != nil {
		t.Fatalf("save initial config without token: %v", err)
	}

	var factoryCalls atomic.Int32
	notifier := &fakeNotifier{}
	var stderr bytes.Buffer

	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			PullerFactory: func(sURL, tok string) InboxClient {
				factoryCalls.Add(1)
				return &HTTPInboxClient{API: httpapi.New(httpapi.Config{BaseURL: sURL, Token: tok}), Token: tok}
			},
			CredentialResolver: func() (string, string, error) {
				_, u, tok, err := config.ResolveClient(cfgPath, "", "")
				return u, tok, err
			},
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			Interval:   20 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()

	// Phase 1: started with no token -> records unauthenticated error without crashing.
	waitUntil(t, 3*time.Second, "unauthenticated status", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && strings.Contains(st.LastError, "未登录")
	})
	if factoryCalls.Load() != 0 {
		t.Fatalf("PullerFactory should not be called without token, got %d", factoryCalls.Load())
	}

	// Phase 2: write old/invalid token -> polls srv1 and gets 401/403.
	if err := config.SaveClient(cfgPath, srv1.URL, oldTok); err != nil {
		t.Fatalf("save old token: %v", err)
	}
	waitUntil(t, 3*time.Second, "401/403 poll errors", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && srv1AuthFailures.Load() >= 2 && strings.Contains(st.LastError, "HTTP 403")
	})
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("PullerFactory calls with unchanged oldTok = %d, want 1", got)
	}

	// Phase 3: update config.yaml with valid access_token -> next poll succeeds!
	if err := config.SaveClient(cfgPath, srv1.URL, newTok1); err != nil {
		t.Fatalf("save valid token: %v", err)
	}
	waitUntil(t, 3*time.Second, "valid token pulls seq 1", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.Cursor == 1 && st.LastError == "" && srv1OKCalls.Load() >= 3
	})
	if got := factoryCalls.Load(); got != 2 {
		t.Fatalf("PullerFactory should not rebuild while config unchanged: got %d, want 2", got)
	}

	// Phase 4: update gateway_url (and token) in config.yaml -> hot-switches to srv2!
	if err := config.SaveClient(cfgPath, srv2.URL, newTok2); err != nil {
		t.Fatalf("save srv2 config: %v", err)
	}
	waitUntil(t, 3*time.Second, "hot switch to srv2", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.ServerURL == srv2.URL && st.Cursor == 1 && st.LastError == ""
	})
	if got := factoryCalls.Load(); got != 3 {
		t.Fatalf("PullerFactory calls after srv2 switch = %d, want 3", got)
	}

	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}

	notes := notifier.snapshot()
	if len(notes) != 2 || notes[0].Body != "srv1-ok" || notes[1].Body != "srv2-ok" {
		t.Fatalf("unexpected notifications: %+v", notes)
	}
	logs := stderr.String()
	for _, secret := range []string{oldTok, newTok1, newTok2} {
		if strings.Contains(logs, secret) {
			t.Fatalf("stderr leaked token %q:\n%s", secret, logs)
		}
	}
	if cnt := strings.Count(logs, "未登录或缺少用户凭据"); cnt != 1 {
		t.Fatalf("expected deduplicated unauthenticated log (count=1), got %d:\n%s", cnt, logs)
	}
}

func TestServiceCorruptConfigRecoversWithoutCrashOrTokenLeak(t *testing.T) {
	for _, k := range []string{"HBOTS_CONFIG", "HBOTS_URL", "BOTGATE_URL", "HBOTS_TOKEN", "BOTGATE_TOKEN"} {
		t.Setenv(k, "")
	}

	const secretTok = "hbots_secret_corrupt_test_token"
	var addSecond atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretTok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		msgs := []InboxItem{{Seq: 1, Kind: "notice", Payload: map[string]any{"title": "第一条", "body": "before-corrupt"}}}
		if addSecond.Load() {
			msgs = append(msgs, InboxItem{Seq: 2, Kind: "notice", Payload: map[string]any{"title": "第二条", "body": "after-heal"}})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": map[string]any{"messages": msgs}})
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, ".hbots", "config.yaml")
	statePath := filepath.Join(tmp, ".hbots", "daemon-state.json")
	sockPath := shortSocketPath(t, "corrupt-heal.sock")
	if err := config.SaveClient(cfgPath, srv.URL, secretTok); err != nil {
		t.Fatalf("save initial config: %v", err)
	}

	var corruptPolls atomic.Int32
	var injectLeakErr atomic.Bool
	notifier := &fakeNotifier{}
	var stderr bytes.Buffer

	done := make(chan error, 1)
	go func() {
		done <- RunService(context.Background(), ServiceOptions{
			PullerFactory: func(sURL, tok string) InboxClient {
				return &HTTPInboxClient{API: httpapi.New(httpapi.Config{BaseURL: sURL, Token: tok}), Token: tok}
			},
			CredentialResolver: func() (string, string, error) {
				if injectLeakErr.Load() {
					corruptPolls.Add(1)
					return "", "", errors.New("parse error near " + secretTok)
				}
				_, u, tok, err := config.ResolveClient(cfgPath, "", "")
				if err != nil {
					corruptPolls.Add(1)
				}
				return u, tok, err
			},
			Notifier:   notifier,
			SocketPath: sockPath,
			StatePath:  statePath,
			Interval:   20 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()

	// Phase 1: healthy initial poll delivers seq 1.
	waitUntil(t, 3*time.Second, "initial cursor 1", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.Cursor == 1 && st.LastError == ""
	})

	// Phase 2: corrupt config.yaml with malformed YAML -> daemon stays alive and records error once.
	if err := os.WriteFile(cfgPath, []byte("gateway_url: [broken\n"), 0o600); err != nil {
		t.Fatalf("corrupt config: %v", err)
	}
	waitUntil(t, 3*time.Second, "corrupt config error recorded across multiple polls", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && strings.Contains(st.LastError, "读取客户端配置失败") && corruptPolls.Load() >= 3
	})

	// Phase 3: verify consecutive resolver errors still redact lastKnownToken even after currentToken was cleared.
	beforeLeakPolls := corruptPolls.Load()
	injectLeakErr.Store(true)
	waitUntil(t, 3*time.Second, "redacted resolver error across consecutive polls", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && strings.Contains(st.LastError, "<redacted>") && !strings.Contains(st.LastError, secretTok) && corruptPolls.Load() >= beforeLeakPolls+3
	})

	// Phase 4: restore config.yaml and publish seq 2 -> daemon self-heals without re-notifying seq 1.
	addSecond.Store(true)
	if err := os.WriteFile(cfgPath, []byte("gateway_url: "+srv.URL+"\naccess_token: "+secretTok+"\n"), 0o600); err != nil {
		t.Fatalf("restore config: %v", err)
	}
	injectLeakErr.Store(false)

	waitUntil(t, 3*time.Second, "self-healed to cursor 2", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath, "")
		return err == nil && st.State == "running" && st.Cursor == 2 && st.LastError == ""
	})

	if err := Stop(context.Background(), sockPath); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunService returned %v", err)
	}

	notes := notifier.snapshot()
	if len(notes) != 2 || notes[0].Body != "before-corrupt" || notes[1].Body != "after-heal" {
		t.Fatalf("unexpected notifications across corrupt/heal cycle: %+v", notes)
	}
	logs := stderr.String()
	if strings.Contains(logs, secretTok) {
		t.Fatalf("stderr leaked secret token:\n%s", logs)
	}
	if cnt := strings.Count(logs, "读取客户端配置失败"); cnt != 1 {
		t.Fatalf("expected deduplicated corrupt-config log (count=1), got %d:\n%s", cnt, logs)
	}
	if cnt := strings.Count(logs, "parse error near <redacted>"); cnt != 1 {
		t.Fatalf("expected deduplicated redacted error log (count=1), got %d:\n%s", cnt, logs)
	}
}
