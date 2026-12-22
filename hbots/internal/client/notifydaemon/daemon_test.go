package notifydaemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

type sentNote struct {
	Title string
	Body  string
}

type fakeNotifier struct {
	mu      sync.Mutex
	notes   []sentNote
	failFor map[string]error
	onNote  func(sentNote)
}

func (f *fakeNotifier) Notify(_ context.Context, title, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for substr, err := range f.failFor {
		if strings.Contains(title, substr) || strings.Contains(body, substr) {
			return err
		}
	}
	note := sentNote{Title: title, Body: body}
	f.notes = append(f.notes, note)
	if f.onNote != nil {
		f.onNote(note)
	}
	return nil
}

func (f *fakeNotifier) snapshot() []sentNote {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentNote(nil), f.notes...)
}

type fakePuller struct {
	mu    sync.Mutex
	calls int
	fn    func(ctx context.Context, call int) (gateway.Inbox, error)
}

func (p *fakePuller) PullInbox(ctx context.Context) (gateway.Inbox, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	fn := p.fn
	p.mu.Unlock()
	return fn(ctx, call)
}

func (p *fakePuller) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestOnceAndDedupAcrossRestartWith0600State(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), ".hbots")
	statePath := filepath.Join(stateDir, "notify-daemon-state.json")

	tickets := []gateway.Ticket{
		{MessageID: "msg-1", FlowID: "flow-1", Repo: "acme/app", PRNumber: 10, Title: "add feature", Status: "pending", ChecksSummary: "passed"},
		{MessageID: "", FlowID: "flow-2", Repo: "acme/api", PRNumber: 11, Title: "fix bug", Status: "pending"},
		{MessageID: "", FlowID: ""}, // ignored
	}
	puller := &fakePuller{fn: func(_ context.Context, _ int) (gateway.Inbox, error) {
		return gateway.Inbox{Tickets: tickets}, nil
	}}
	notifier := &fakeNotifier{}
	var stderr bytes.Buffer

	if err := Run(context.Background(), Options{
		Puller:    puller,
		Notifier:  notifier,
		StatePath: statePath,
		Once:      true,
		Stderr:    &stderr,
	}); err != nil {
		t.Fatalf("first Run(--once): %v", err)
	}
	if puller.callCount() != 1 {
		t.Fatalf("pull calls = %d, want 1", puller.callCount())
	}
	got := notifier.snapshot()
	if len(got) != 2 {
		t.Fatalf("first run notifications = %d, want 2: %+v", len(got), got)
	}
	if !strings.Contains(got[0].Title, "acme/app #10") || !strings.Contains(got[0].Body, "add feature") {
		t.Fatalf("unexpected first notification: %+v", got[0])
	}

	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("state file mode = %04o, want 0600", perm)
	}
	dinfo, err := os.Stat(stateDir)
	if err != nil {
		t.Fatalf("stat state dir: %v", err)
	}
	if perm := dinfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("state dir mode = %04o, want 0700", perm)
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("readdir state dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".notify-state-") {
			t.Fatalf("stale temp file left behind: %s", e.Name())
		}
	}

	// Simulate daemon restart with one additional unseen ticket.
	tickets = append(tickets, gateway.Ticket{MessageID: "msg-3", FlowID: "flow-3", Repo: "acme/web", PRNumber: 12, Title: "release"})
	notifier2 := &fakeNotifier{}
	if err := Run(context.Background(), Options{
		Puller:    puller,
		Notifier:  notifier2,
		StatePath: statePath,
		Once:      true,
		Stderr:    &stderr,
	}); err != nil {
		t.Fatalf("second Run(--once): %v", err)
	}
	got2 := notifier2.snapshot()
	if len(got2) != 1 || !strings.Contains(got2[0].Title, "acme/web #12") {
		t.Fatalf("restart notifications = %+v, want only msg-3", got2)
	}
}

func TestSingleNotificationFailureAndPullFailureRetry(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "state.json")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr bytes.Buffer
	notifier := &fakeNotifier{
		failFor: map[string]error{"flaky": errors.New("osascript transient error")},
	}
	puller := &fakePuller{fn: func(_ context.Context, call int) (gateway.Inbox, error) {
		switch call {
		case 1:
			return gateway.Inbox{}, errors.New("temporary gateway outage")
		case 2:
			return gateway.Inbox{Tickets: []gateway.Ticket{
				{MessageID: "msg-bad", FlowID: "flow-bad", Repo: "acme/app", PRNumber: 1, Title: "flaky item"},
				{MessageID: "msg-ok", FlowID: "flow-ok", Repo: "acme/app", PRNumber: 2, Title: "good item"},
			}}, nil
		default:
			// Clear transient notification error on round 3 so msg-bad succeeds on retry.
			notifier.mu.Lock()
			delete(notifier.failFor, "flaky")
			notifier.mu.Unlock()
			notifier.onNote = func(n sentNote) {
				if strings.Contains(n.Body, "flaky item") {
					cancel()
				}
			}
			return gateway.Inbox{Tickets: []gateway.Ticket{
				{MessageID: "msg-bad", FlowID: "flow-bad", Repo: "acme/app", PRNumber: 1, Title: "flaky item"},
				{MessageID: "msg-ok", FlowID: "flow-ok", Repo: "acme/app", PRNumber: 2, Title: "good item"},
			}}, nil
		}
	}}

	if err := Run(ctx, Options{
		Puller:    puller,
		Notifier:  notifier,
		StatePath: statePath,
		Interval:  5 * time.Millisecond,
		Stderr:    &stderr,
	}); err != nil {
		t.Fatalf("Run returned error on cancel: %v", err)
	}

	got := notifier.snapshot()
	if len(got) != 2 {
		t.Fatalf("notifications = %+v, want 2 (good item then retried flaky item)", got)
	}
	if !strings.Contains(got[0].Body, "good item") || !strings.Contains(got[1].Body, "flaky item") {
		t.Fatalf("unexpected notification order: %+v", got)
	}
	if !strings.Contains(stderr.String(), "拉取 Inbox 失败") || !strings.Contains(stderr.String(), "发送通知失败") {
		t.Fatalf("expected pull and notify errors logged to stderr, got:\n%s", stderr.String())
	}
}

func TestCancelExitsGracefully(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "state.json")

	// Already canceled context exits without pulling.
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	p0 := &fakePuller{fn: func(_ context.Context, _ int) (gateway.Inbox, error) {
		t.Fatal("should not pull when context is already canceled")
		return gateway.Inbox{}, nil
	}}
	if err := Run(canceled, Options{Puller: p0, Notifier: &fakeNotifier{}, StatePath: statePath, Interval: time.Hour}); err != nil {
		t.Fatalf("already-canceled Run: %v", err)
	}

	// Active daemon exits promptly when context is canceled.
	ctx, cancel := context.WithCancel(context.Background())
	polled := make(chan struct{}, 1)
	p1 := &fakePuller{fn: func(_ context.Context, _ int) (gateway.Inbox, error) {
		select {
		case polled <- struct{}{}:
		default:
		}
		return gateway.Inbox{}, nil
	}}
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Puller: p1, Notifier: &fakeNotifier{}, StatePath: statePath, Interval: time.Hour})
	}()
	<-polled
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after cancel returned %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not exit after context cancellation")
	}
}

func TestOnceReturnsPullError(t *testing.T) {
	t.Parallel()
	puller := &fakePuller{fn: func(_ context.Context, _ int) (gateway.Inbox, error) {
		return gateway.Inbox{}, errors.New("boom")
	}}
	err := Run(context.Background(), Options{
		Puller:    puller,
		Notifier:  &fakeNotifier{},
		StatePath: filepath.Join(t.TempDir(), "state.json"),
		Once:      true,
		Stderr:    &bytes.Buffer{},
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Run(--once) err = %v, want boom", err)
	}
}

func TestOSAScriptArgsNoInterpolationOrShell(t *testing.T) {
	t.Parallel()
	maliciousTitle := `-e " & do shell script "whoami" & " $(id)` + "\x00"
	maliciousBody := "'single' `uname -a` \n --flag \"quoted\" \x00 end"

	var gotName string
	var gotArgs []string
	n := &OSAScriptNotifier{
		run: func(_ context.Context, name string, args ...string) error {
			gotName = name
			gotArgs = append([]string(nil), args...)
			return nil
		},
	}
	if err := n.Notify(context.Background(), maliciousTitle, maliciousBody); err != nil {
		t.Fatalf("OSAScriptNotifier.Notify: %v", err)
	}
	if gotName != "osascript" {
		t.Fatalf("command = %q, want osascript", gotName)
	}
	wantPrefix := []string{
		"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run",
		"--",
	}
	if len(gotArgs) != len(wantPrefix)+2 {
		t.Fatalf("len(args) = %d, want %d: %q", len(gotArgs), len(wantPrefix)+2, gotArgs)
	}
	for i, want := range wantPrefix {
		if gotArgs[i] != want {
			t.Fatalf("args[%d] = %q, want %q", i, gotArgs[i], want)
		}
		if strings.Contains(gotArgs[i], "whoami") || strings.Contains(gotArgs[i], "uname") {
			t.Fatalf("untrusted text leaked into script arg[%d]: %q", i, gotArgs[i])
		}
	}
	if gotArgs[len(wantPrefix)] != strings.ReplaceAll(maliciousTitle, "\x00", "") {
		t.Fatalf("title argv = %q", gotArgs[len(wantPrefix)])
	}
	if gotArgs[len(wantPrefix)+1] != strings.ReplaceAll(maliciousBody, "\x00", "") {
		t.Fatalf("body argv = %q", gotArgs[len(wantPrefix)+1])
	}
}

func TestStderrNotifierFallback(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	n := &StderrNotifier{Writer: &buf}
	if err := n.Notify(context.Background(), "HBots 审批", "PR #1\x00 ready"); err != nil {
		t.Fatalf("StderrNotifier.Notify: %v", err)
	}
	if got := buf.String(); got != "[hbots notify] HBots 审批: PR #1 ready\n" {
		t.Fatalf("stderr output = %q", got)
	}
}

func TestLoadStateRejectsCorruptJSONAndValidation(t *testing.T) {
	t.Parallel()
	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), Options{Puller: &fakePuller{}, Notifier: &fakeNotifier{}, StatePath: badPath, Once: true}); err == nil {
		t.Fatal("expected corrupt state JSON to fail")
	}
	if err := Run(context.Background(), Options{}); err == nil {
		t.Fatal("expected nil Puller to fail")
	}
	if err := Run(context.Background(), Options{Puller: &fakePuller{}, Interval: -time.Second, StatePath: filepath.Join(t.TempDir(), "s.json")}); err == nil {
		t.Fatal("expected negative interval to fail")
	}
}
