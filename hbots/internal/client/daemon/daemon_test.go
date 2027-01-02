package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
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
	fn    func(ctx context.Context, call int) (approval.Inbox, error)
}

func (p *fakePuller) PullInbox(ctx context.Context) (approval.Inbox, error) {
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
	statePath := filepath.Join(stateDir, "daemon-state.json")

	tickets := []approval.Ticket{
		{MessageID: "msg-1", FlowID: "flow-1", Repo: "acme/app", PRNumber: 10, Title: "add feature", Status: "pending", ChecksSummary: "passed"},
		{MessageID: "", FlowID: "flow-2", Repo: "acme/api", PRNumber: 11, Title: "fix bug", Status: "pending"},
		{MessageID: "", FlowID: ""}, // ignored
	}
	puller := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
		return approval.Inbox{Tickets: tickets}, nil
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
		if strings.HasPrefix(e.Name(), ".daemon-state-") {
			t.Fatalf("stale temp file left behind: %s", e.Name())
		}
	}

	// Simulate daemon restart with one additional unseen ticket.
	tickets = append(tickets, approval.Ticket{MessageID: "msg-3", FlowID: "flow-3", Repo: "acme/web", PRNumber: 12, Title: "release"})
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
	puller := &fakePuller{fn: func(_ context.Context, call int) (approval.Inbox, error) {
		switch call {
		case 1:
			return approval.Inbox{}, errors.New("temporary gateway outage")
		case 2:
			return approval.Inbox{Tickets: []approval.Ticket{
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
			return approval.Inbox{Tickets: []approval.Ticket{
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
	p0 := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
		t.Fatal("should not pull when context is already canceled")
		return approval.Inbox{}, nil
	}}
	if err := Run(canceled, Options{Puller: p0, Notifier: &fakeNotifier{}, StatePath: statePath, Interval: time.Hour}); err != nil {
		t.Fatalf("already-canceled Run: %v", err)
	}

	// Active daemon exits promptly when context is canceled.
	ctx, cancel := context.WithCancel(context.Background())
	polled := make(chan struct{}, 1)
	p1 := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
		select {
		case polled <- struct{}{}:
		default:
		}
		return approval.Inbox{}, nil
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
	puller := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
		return approval.Inbox{}, errors.New("boom")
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

func breakStateSavePath(t *testing.T, parentDir, statePath string) func() {
	t.Helper()
	if runtime.GOOS == "windows" {
		if err := os.Mkdir(statePath, 0o700); err != nil {
			t.Fatalf("mkdir blocker at statePath: %v", err)
		}
		return func() {
			if err := os.Remove(statePath); err != nil {
				t.Fatalf("remove blocker dir: %v", err)
			}
		}
	}
	if err := os.RemoveAll(parentDir); err != nil {
		t.Fatalf("remove state parent dir: %v", err)
	}
	if err := os.WriteFile(parentDir, []byte("not-a-directory"), 0o600); err != nil {
		t.Fatalf("write blocker file at parentDir: %v", err)
	}
	return func() {
		if err := os.Remove(parentDir); err != nil {
			t.Fatalf("remove blocker file: %v", err)
		}
	}
}

func TestSaveFailureRetryAndOnceReturnsError(t *testing.T) {
	t.Parallel()

	t.Run("once returns save error", func(t *testing.T) {
		t.Parallel()
		parentDir := filepath.Join(t.TempDir(), "state-parent")
		statePath := filepath.Join(parentDir, "state.json")

		ticket := approval.Ticket{MessageID: "msg-once-fail", Repo: "acme/app", PRNumber: 1, Title: "save fail"}
		puller := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
			return approval.Inbox{Tickets: []approval.Ticket{ticket}}, nil
		}}
		notifier := &fakeNotifier{
			onNote: func(sentNote) {
				_ = breakStateSavePath(t, parentDir, statePath)
			},
		}

		err := Run(context.Background(), Options{
			Puller:    puller,
			Notifier:  notifier,
			StatePath: statePath,
			Once:      true,
			Stderr:    &bytes.Buffer{},
		})
		if err == nil || !strings.Contains(err.Error(), "保存去重状态失败") {
			t.Fatalf("Run(--once) err = %v, want 保存去重状态失败", err)
		}
		if got := notifier.snapshot(); len(got) != 1 {
			t.Fatalf("notifications = %d, want 1", len(got))
		}
	})

	t.Run("pollOnce retries dirty state even on empty inbox without duplicate notify", func(t *testing.T) {
		t.Parallel()
		parentDir := filepath.Join(t.TempDir(), "state-parent")
		statePath := filepath.Join(parentDir, "state.json")

		store, err := LoadState(statePath)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}

		ticket := approval.Ticket{MessageID: "msg-retry-1", Repo: "acme/app", PRNumber: 2, Title: "retry save"}
		var repair func()
		notifier := &fakeNotifier{}
		notifier.onNote = func(sentNote) {
			repair = breakStateSavePath(t, parentDir, statePath)
			notifier.onNote = nil
		}

		pullSame := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
			return approval.Inbox{Tickets: []approval.Ticket{ticket}}, nil
		}}
		pullEmpty := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
			return approval.Inbox{}, nil
		}}

		// Round 1: Notify succeeds, Save fails -> returns error and keeps dirty state.
		var stderr bytes.Buffer
		if err := pollOnce(context.Background(), pullSame, notifier, store, &stderr); err == nil {
			t.Fatal("first pollOnce: expected save error, got nil")
		}
		if !store.Dirty() {
			t.Fatal("expected store.Dirty() to be true after failed Save")
		}
		if got := notifier.snapshot(); len(got) != 1 {
			t.Fatalf("after round 1 notifications = %d, want 1", len(got))
		}

		// Round 2 (still broken): returns error, stays dirty, does NOT duplicate-notify.
		if err := pollOnce(context.Background(), pullSame, notifier, store, &stderr); err == nil {
			t.Fatal("second pollOnce while path broken: expected error, got nil")
		}
		if !store.Dirty() {
			t.Fatal("expected store.Dirty() to remain true while path is broken")
		}
		if got := notifier.snapshot(); len(got) != 1 {
			t.Fatalf("after round 2 notifications = %d, want 1", len(got))
		}

		// Repair the path.
		repair()

		// Round 3 (empty inbox): retries saving pending dirty state and clears dirty.
		if err := pollOnce(context.Background(), pullEmpty, notifier, store, &stderr); err != nil {
			t.Fatalf("third pollOnce after repair: %v", err)
		}
		if store.Dirty() {
			t.Fatal("expected store.Dirty() to be cleared after successful retry")
		}

		reloaded, err := LoadState(statePath)
		if err != nil {
			t.Fatalf("LoadState after retry: %v", err)
		}
		if !reloaded.Has("msg-retry-1") {
			t.Fatal("expected msg-retry-1 persisted to disk after retry")
		}

		// Round 4 (same ticket again): still no duplicate notification.
		if err := pollOnce(context.Background(), pullSame, notifier, store, &stderr); err != nil {
			t.Fatalf("fourth pollOnce: %v", err)
		}
		if got := notifier.snapshot(); len(got) != 1 {
			t.Fatalf("after round 4 notifications = %d, want 1", len(got))
		}
	})

	t.Run("daemon loop logs save failure and recovers on next poll", func(t *testing.T) {
		t.Parallel()
		parentDir := filepath.Join(t.TempDir(), "state-parent")
		statePath := filepath.Join(parentDir, "state.json")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var (
			mu       sync.Mutex
			repair   func()
			repaired bool
		)
		ticket := approval.Ticket{MessageID: "msg-loop-retry", Repo: "acme/app", PRNumber: 3, Title: "loop retry"}
		notifier := &fakeNotifier{}
		notifier.onNote = func(sentNote) {
			mu.Lock()
			repair = breakStateSavePath(t, parentDir, statePath)
			mu.Unlock()
			notifier.onNote = nil
		}

		puller := &fakePuller{fn: func(_ context.Context, call int) (approval.Inbox, error) {
			if call >= 2 {
				mu.Lock()
				if repair != nil && !repaired {
					repair()
					repaired = true
				}
				mu.Unlock()
			}
			if call >= 3 {
				if st, err := LoadState(statePath); err == nil && st.Has("msg-loop-retry") {
					cancel()
				}
			}
			return approval.Inbox{Tickets: []approval.Ticket{ticket}}, nil
		}}

		var stderr bytes.Buffer
		if err := Run(ctx, Options{
			Puller:    puller,
			Notifier:  notifier,
			StatePath: statePath,
			Interval:  5 * time.Millisecond,
			Stderr:    &stderr,
		}); err != nil {
			t.Fatalf("daemon Run returned error: %v", err)
		}
		if got := notifier.snapshot(); len(got) != 1 {
			t.Fatalf("notifications = %d, want 1", len(got))
		}
		if !strings.Contains(stderr.String(), "保存去重状态失败") {
			t.Fatalf("expected save failure logged to stderr, got:\n%s", stderr.String())
		}
		reloaded, err := LoadState(statePath)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if !reloaded.Has("msg-loop-retry") {
			t.Fatal("expected msg-loop-retry persisted after daemon retry")
		}
	})
}

func TestConcurrentStateStoresDoNotOverwrite(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "state.json")

	// Sequential two-store view: s1 and s2 both load before either saves.
	s1, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState s1: %v", err)
	}
	s2, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState s2: %v", err)
	}
	s1.Mark("id-first", time.Now())
	if err := s1.Save(); err != nil {
		t.Fatalf("s1.Save: %v", err)
	}
	s2.Mark("id-second", time.Now())
	if err := s2.Save(); err != nil {
		t.Fatalf("s2.Save: %v", err)
	}

	// Concurrent goroutines each loading and saving their own IDs.
	const workers = 8
	start := make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			store, err := LoadState(statePath)
			if err != nil {
				errCh <- err
				return
			}
			<-start
			store.Mark(fmt.Sprintf("worker-%d", idx), time.Now())
			errCh <- store.Save()
		}(i)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent Save error: %v", err)
		}
	}

	final, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState final: %v", err)
	}
	for _, id := range []string{"id-first", "id-second"} {
		if !final.Has(id) {
			t.Fatalf("final state lost %q", id)
		}
	}
	for i := range workers {
		id := fmt.Sprintf("worker-%d", i)
		if !final.Has(id) {
			t.Fatalf("final state lost %q", id)
		}
	}

	if runtime.GOOS != "windows" {
		linfo, err := os.Stat(statePath + ".lock")
		if err != nil {
			t.Fatalf("stat lock file: %v", err)
		}
		if perm := linfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("lock file mode = %04o, want 0600", perm)
		}
	}
}

func TestConcurrentOnceRunsDeduplicateAndMerge(t *testing.T) {
	t.Parallel()

	t.Run("same ticket notified only once across concurrent runs", func(t *testing.T) {
		t.Parallel()
		statePath := filepath.Join(t.TempDir(), "state.json")

		const runners = 4
		start := make(chan struct{})
		sharedTicket := approval.Ticket{MessageID: "msg-shared", Repo: "acme/app", PRNumber: 99, Title: "concurrent pr"}
		notifier := &fakeNotifier{
			onNote: func(sentNote) {
				// Hold lock briefly to guarantee overlap with sibling goroutines.
				time.Sleep(40 * time.Millisecond)
			},
		}

		errCh := make(chan error, runners)
		var wg sync.WaitGroup
		for range runners {
			wg.Add(1)
			go func() {
				defer wg.Done()
				puller := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
					<-start
					return approval.Inbox{Tickets: []approval.Ticket{sharedTicket}}, nil
				}}
				var stderr bytes.Buffer
				errCh <- Run(context.Background(), Options{
					Puller:    puller,
					Notifier:  notifier,
					StatePath: statePath,
					Once:      true,
					Stderr:    &stderr,
				})
			}()
		}
		close(start)
		wg.Wait()
		close(errCh)

		for err := range errCh {
			if err != nil {
				t.Fatalf("concurrent Run(--once) error: %v", err)
			}
		}
		if got := notifier.snapshot(); len(got) != 1 {
			t.Fatalf("notifications for shared ticket = %d, want 1: %+v", len(got), got)
		}
		final, err := LoadState(statePath)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if !final.Has("msg-shared") {
			t.Fatal("expected msg-shared in final state")
		}
	})

	t.Run("distinct tickets from concurrent runs are all preserved", func(t *testing.T) {
		t.Parallel()
		statePath := filepath.Join(t.TempDir(), "state.json")

		tickets := []approval.Ticket{
			{MessageID: "msg-alpha", Repo: "acme/a", PRNumber: 1, Title: "alpha"},
			{MessageID: "msg-beta", Repo: "acme/b", PRNumber: 2, Title: "beta"},
		}
		start := make(chan struct{})
		notifier := &fakeNotifier{
			onNote: func(sentNote) {
				time.Sleep(30 * time.Millisecond)
			},
		}

		errCh := make(chan error, len(tickets))
		var wg sync.WaitGroup
		for _, tk := range tickets {
			wg.Add(1)
			go func(ticket approval.Ticket) {
				defer wg.Done()
				puller := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
					<-start
					return approval.Inbox{Tickets: []approval.Ticket{ticket}}, nil
				}}
				var stderr bytes.Buffer
				errCh <- Run(context.Background(), Options{
					Puller:    puller,
					Notifier:  notifier,
					StatePath: statePath,
					Once:      true,
					Stderr:    &stderr,
				})
			}(tk)
		}
		close(start)
		wg.Wait()
		close(errCh)

		for err := range errCh {
			if err != nil {
				t.Fatalf("concurrent Run(--once) error: %v", err)
			}
		}
		if got := notifier.snapshot(); len(got) != 2 {
			t.Fatalf("notifications = %d, want 2: %+v", len(got), got)
		}
		final, err := LoadState(statePath)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		for _, tk := range tickets {
			if !final.Has(tk.MessageID) {
				t.Fatalf("final state missing %q", tk.MessageID)
			}
		}
	})
}

func TestLockWaitRespectsContextCancel(t *testing.T) {
	t.Parallel()
	statePath := filepath.Join(t.TempDir(), "state.json")

	held, err := acquireFileLock(context.Background(), statePath+".lock", time.Second)
	if err != nil {
		t.Fatalf("acquireFileLock: %v", err)
	}
	defer func() { _ = held.Unlock() }()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	notifier := &fakeNotifier{}
	puller := &fakePuller{fn: func(_ context.Context, _ int) (approval.Inbox, error) {
		return approval.Inbox{Tickets: []approval.Ticket{
			{MessageID: "msg-blocked", Repo: "acme/app", PRNumber: 7, Title: "blocked"},
		}}, nil
	}}

	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			Puller:    puller,
			Notifier:  notifier,
			StatePath: statePath,
			Once:      true,
			Stderr:    &bytes.Buffer{},
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after ctx cancel during lock wait = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run hung while waiting for locked state file after ctx cancel")
	}
	if got := notifier.snapshot(); len(got) != 0 {
		t.Fatalf("expected 0 notifications when lock wait canceled, got %d", len(got))
	}
}
