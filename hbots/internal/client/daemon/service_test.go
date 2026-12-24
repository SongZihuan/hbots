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

	waitUntil(t, 3*time.Second, "initial unread notifications", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath)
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
	st, err := Probe(context.Background(), sockPath, statePath)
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

	stoppedSt, err := Probe(context.Background(), sockPath, statePath)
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
			Interval:   20 * time.Millisecond,
			Stderr:     &stderr,
		})
	}()
	waitUntil(t, 3*time.Second, "restart cursor 4", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath)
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
	waitUntil(t, 4*time.Second, "recovery to cursor 12", func() bool {
		st, err := Probe(context.Background(), sockPath, statePath)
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

	saved, err := LoadCursor(statePath)
	if err != nil || saved.Cursor != 12 {
		t.Fatalf("saved cursor = %+v err=%v, want 12", saved, err)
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
		st, err := Probe(context.Background(), sockPath, statePath)
		return err == nil && st.State == "running" && strings.Contains(st.LastError, "toast failed")
	})

	st, err := Probe(context.Background(), sockPath, statePath)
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
		st, err := Probe(context.Background(), sockPath, statePath)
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
	for _, want := range []string{LaunchAgentLabel, "client", "daemon", "start", "--foreground", "--interval", "30s", "LimitLoadToSessionType", "Aqua", "config &amp; prod.yaml"} {
		if !strings.Contains(string(macBytes), want) {
			t.Fatalf("darwin plist missing %q:\n%s", want, macBytes)
		}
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
	for _, want := range []string{"<LogonTrigger>", "<LogonType>InteractiveToken</LogonType>", "hbots.exe", "client daemon start --foreground"} {
		if !strings.Contains(string(winBytes), want) {
			t.Fatalf("windows task XML missing %q:\n%s", want, winBytes)
		}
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
	if _, err := LoadCursor(bad); err == nil {
		t.Fatal("expected corrupt cursor JSON error")
	}
	neg := filepath.Join(t.TempDir(), "neg.json")
	if err := os.WriteFile(neg, []byte(`{"cursor":-1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCursor(neg); err == nil {
		t.Fatal("expected negative cursor error")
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
