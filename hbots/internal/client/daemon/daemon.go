// Package daemon implements a zero-dependency local client daemon that polls
// BotGate Inbox and triggers OS notifications with persistent 0600 deduplication state.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

const (
	DefaultInterval = 15 * time.Second
	stateDirMode    = 0o700
	stateFileMode   = 0o600
)

type InboxPuller interface {
	PullInbox(context.Context) (gateway.Inbox, error)
}
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}
type Options struct {
	Puller    InboxPuller
	Notifier  Notifier
	StatePath string
	Interval  time.Duration
	Once      bool
	Stderr    io.Writer
}

func DefaultNotifier(stderr io.Writer) Notifier {
	if runtime.GOOS == "darwin" {
		return &OSAScriptNotifier{}
	}
	return &StderrNotifier{Writer: stderr}
}

// OSAScriptArgs passes title and body strictly via argv, never into script text.
func OSAScriptArgs(title, body string) []string {
	return []string{"-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", "--", strings.ReplaceAll(title, "\x00", ""), strings.ReplaceAll(body, "\x00", "")}
}

type OSAScriptNotifier struct {
	run func(ctx context.Context, name string, args ...string) error
}

func (n *OSAScriptNotifier) Notify(ctx context.Context, title, body string) error {
	args := OSAScriptArgs(title, body)
	if n.run != nil {
		return n.run(ctx, "osascript", args...)
	}
	if out, err := exec.CommandContext(ctx, "osascript", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("osascript: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

type StderrNotifier struct{ Writer io.Writer }

func (n *StderrNotifier) Notify(_ context.Context, title, body string) error {
	w := n.Writer
	if w == nil {
		w = os.Stderr
	}
	_, err := fmt.Fprintf(w, "[hbots notify] %s: %s\n", strings.ReplaceAll(title, "\x00", ""), strings.ReplaceAll(body, "\x00", ""))
	return err
}

// StateStore persists notified entry IDs atomically with 0600 permissions.
type StateStore struct {
	path    string
	seen    map[string]time.Time
	pending map[string]time.Time
}

func DefaultStatePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hbots", "daemon-state.json"), nil
}

func readStateFile(path string) (map[string]time.Time, map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]time.Time{}, map[string]json.RawMessage{}, nil
		}
		return nil, nil, err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, nil, err
	}
	seen := make(map[string]time.Time, len(root))
	extra := make(map[string]json.RawMessage)
	for k, v := range root {
		if k == clientCursorsKey {
			extra[k] = v
			continue
		}
		var ts time.Time
		if err := json.Unmarshal(v, &ts); err != nil {
			return nil, nil, err
		}
		seen[k] = ts
	}
	return seen, extra, nil
}

func mergeSeen(disk, pending map[string]time.Time) map[string]time.Time {
	merged := make(map[string]time.Time, len(disk)+len(pending))
	for id, ts := range disk {
		merged[id] = ts
	}
	for id, ts := range pending {
		if _, ok := merged[id]; !ok {
			merged[id] = ts
		}
	}
	return merged
}

func ensureStateDir(dir string) error {
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) || filepath.Base(dir) == ".hbots" {
		if err := os.Chmod(dir, stateDirMode); err != nil {
			return err
		}
	}
	return nil
}

func LoadState(path string) (*StateStore, error) {
	seen, _, err := readStateFile(path)
	if err != nil {
		return nil, err
	}
	return &StateStore{
		path:    path,
		seen:    seen,
		pending: map[string]time.Time{},
	}, nil
}

func (s *StateStore) lockPath() string { return s.path + ".lock" }
func (s *StateStore) Dirty() bool      { return len(s.pending) > 0 }
func (s *StateStore) Has(id string) bool {
	_, ok := s.seen[id]
	return ok
}

func (s *StateStore) Mark(id string, now time.Time) {
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	if s.pending == nil {
		s.pending = map[string]time.Time{}
	}
	ts := now.UTC()
	s.seen[id] = ts
	s.pending[id] = ts
}

func (s *StateStore) reloadLocked() error {
	diskSeen, _, err := readStateFile(s.path)
	if err != nil {
		return err
	}
	s.seen = mergeSeen(diskSeen, s.pending)
	return nil
}

func (s *StateStore) Save() error { return s.saveWithContext(context.Background()) }

func (s *StateStore) saveWithContext(ctx context.Context) error {
	lock, err := acquireFileLock(ctx, s.lockPath(), defaultLockTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()
	return s.saveLocked()
}

func (s *StateStore) saveLocked() error {
	diskSeen, extra, err := readStateFile(s.path)
	if err != nil {
		return err
	}
	merged := mergeSeen(diskSeen, s.pending)
	out := make(map[string]any, len(merged)+len(extra))
	for k, v := range extra {
		out[k] = v
	}
	for id, ts := range merged {
		out[id] = ts
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := ensureStateDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".daemon-state-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err = tmp.Chmod(stateFileMode); err == nil {
		_, err = tmp.Write(append(raw, '\n'))
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, s.path)
	}
	if err == nil {
		err = os.Chmod(s.path, stateFileMode)
	}
	if err != nil {
		return err
	}
	s.seen = merged
	clear(s.pending)
	return nil
}

func Run(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Puller == nil {
		return fmt.Errorf("缺少 Inbox 拉取器")
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Notifier == nil {
		opts.Notifier = DefaultNotifier(opts.Stderr)
	}
	if opts.Interval == 0 {
		opts.Interval = DefaultInterval
	} else if opts.Interval < 0 {
		return fmt.Errorf("轮询间隔必须大于 0")
	}
	if opts.StatePath = strings.TrimSpace(opts.StatePath); opts.StatePath == "" {
		var err error
		if opts.StatePath, err = DefaultStatePath(); err != nil {
			return err
		}
	}
	store, err := LoadState(opts.StatePath)
	if err != nil {
		return fmt.Errorf("加载去重状态失败: %w", err)
	}
	if ctx.Err() != nil {
		return nil
	}
	poll := func() error {
		if err := pollOnce(ctx, opts.Puller, opts.Notifier, store, opts.Stderr); err != nil && ctx.Err() == nil {
			if !opts.Once {
				_, _ = fmt.Fprintf(opts.Stderr, "daemon: %v\n", err)
			}
			return err
		}
		return nil
	}
	if err := poll(); opts.Once {
		return err
	}
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_ = poll()
		}
	}
}

func pollOnce(ctx context.Context, puller InboxPuller, notifier Notifier, store *StateStore, stderr io.Writer) error {
	inbox, err := puller.PullInbox(ctx)
	if err != nil {
		if ctx.Err() == nil && store.Dirty() {
			_ = store.saveWithContext(ctx)
		}
		return fmt.Errorf("拉取 Inbox 失败: %w", err)
	}
	if inbox.Warning != "" {
		_, _ = fmt.Fprintf(stderr, "daemon: 警告: %s\n", inbox.Warning)
	}
	if len(inbox.Tickets) == 0 && !store.Dirty() {
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	lock, err := acquireFileLock(ctx, store.lockPath(), defaultLockTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("获取去重状态锁失败: %w", err)
	}
	defer func() { _ = lock.Unlock() }()

	if err := store.reloadLocked(); err != nil {
		return fmt.Errorf("加载去重状态失败: %w", err)
	}

	var saveErr error
	for _, t := range inbox.Tickets {
		if ctx.Err() != nil {
			return nil
		}
		id := ticketID(t)
		if id == "" || store.Has(id) {
			continue
		}
		title, body := FormatNotification(t)
		if err := notifier.Notify(ctx, title, body); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			_, _ = fmt.Fprintf(stderr, "daemon: 发送通知失败 (%s): %v\n", id, err)
			continue
		}
		store.Mark(id, time.Now())
		if err := store.saveLocked(); err != nil {
			saveErr = err
		} else {
			saveErr = nil
		}
	}
	if store.Dirty() && saveErr == nil {
		if err := store.saveLocked(); err != nil {
			saveErr = err
		}
	}
	if saveErr != nil {
		return fmt.Errorf("保存去重状态失败: %w", saveErr)
	}
	return nil
}

func FormatNotification(t gateway.Ticket) (string, string) {
	title := "HBots 待审批工单"
	if t.Repo != "" && t.PRNumber > 0 {
		title = fmt.Sprintf("HBots 审批：%s #%d", t.Repo, t.PRNumber)
	} else if t.Repo != "" {
		title = fmt.Sprintf("HBots 审批：%s", t.Repo)
	}
	parts := make([]string, 0, 3)
	for _, s := range []string{t.Title, t.Status, t.ChecksSummary} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return title, ticketID(t)
	}
	return title, strings.Join(parts, " · ")
}
func ticketID(t gateway.Ticket) string {
	if id := strings.TrimSpace(t.MessageID); id != "" {
		return id
	}
	return strings.TrimSpace(t.FlowID)
}
