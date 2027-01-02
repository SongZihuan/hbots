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

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
)

// 默认轮询间隔以及去重状态目录与文件权限常量。
const (
	DefaultInterval = 15 * time.Second
	stateDirMode    = 0o700
	stateFileMode   = 0o600
)

// InboxPuller 定义拉取待审批收件箱的接口。
type InboxPuller interface {
	PullInbox(context.Context) (approval.Inbox, error)
}

// Notifier 定义桌面通知发送接口。
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}

// Options 配置轻量级收件箱轮询守护进程。
type Options struct {
	Puller    InboxPuller
	Notifier  Notifier
	StatePath string
	Interval  time.Duration
	Once      bool
	Stderr    io.Writer
}

// DefaultNotifier 按当前操作系统返回默认的通知发送器。
func DefaultNotifier(stderr io.Writer) Notifier {
	if runtime.GOOS == "darwin" {
		return &OSAScriptNotifier{}
	}
	return &StderrNotifier{Writer: stderr}
}

// OSAScriptArgs 通过 argv 传递标题与正文，避免将不可信文本拼入 AppleScript 源码。
func OSAScriptArgs(title, body string) []string {
	return []string{"-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", "--", strings.ReplaceAll(title, "\x00", ""), strings.ReplaceAll(body, "\x00", "")}
}

// OSAScriptNotifier 通过 macOS osascript 弹出桌面通知。
type OSAScriptNotifier struct {
	run func(ctx context.Context, name string, args ...string) error
}

// Notify 调用 osascript 发送系统桌面通知。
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

// StderrNotifier 将通知内容打印到标准错误输出或指定 Writer。
type StderrNotifier struct{ Writer io.Writer }

// Notify 向目标输出流写入一行格式化的通知记录。
func (n *StderrNotifier) Notify(_ context.Context, title, body string) error {
	w := n.Writer
	if w == nil {
		w = os.Stderr
	}
	_, err := fmt.Fprintf(w, "[hbots notify] %s: %s\n", strings.ReplaceAll(title, "\x00", ""), strings.ReplaceAll(body, "\x00", ""))
	return err
}

// StateStore 以 0600 权限原子持久化已通知条目 ID 以实现去重。
type StateStore struct {
	path    string
	seen    map[string]time.Time
	pending map[string]time.Time
}

// DefaultStatePath 返回默认的守护进程状态文件路径 ~/.hbots/daemon-state.json。
func DefaultStatePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hbots", "daemon-state.json"), nil
}

// readStateFile 从磁盘读取已通知 ID 时间戳映射；文件不存在时返回空映射。
func readStateFile(path string) (map[string]time.Time, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]time.Time{}, nil
		}
		return nil, err
	}
	seen := map[string]time.Time{}
	if err := json.Unmarshal(raw, &seen); err != nil {
		return nil, err
	}
	if seen == nil {
		seen = map[string]time.Time{}
	}
	return seen, nil
}

// mergeSeen 合并磁盘状态与内存待落盘记录，优先保留磁盘已有时间戳。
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

// ensureStateDir 确保状态文件父目录存在并在新建或为 .hbots 时收紧为 0700。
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

// LoadState 加载指定路径的去重状态文件并返回 [*StateStore]。
func LoadState(path string) (*StateStore, error) {
	seen, err := readStateFile(path)
	if err != nil {
		return nil, err
	}
	return &StateStore{
		path:    path,
		seen:    seen,
		pending: map[string]time.Time{},
	}, nil
}

// lockPath 返回状态文件对应的协作锁文件路径。
func (s *StateStore) lockPath() string { return s.path + ".lock" }

// Dirty 报告是否存在尚未写入磁盘的待提交通知记录。
func (s *StateStore) Dirty() bool { return len(s.pending) > 0 }

// Has 报告指定条目 ID 是否已被记录为已通知。
func (s *StateStore) Has(id string) bool {
	_, ok := s.seen[id]
	return ok
}

// Mark 在内存中将条目 ID 标记为已通知并加入待落盘队列。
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

// reloadLocked 在持有文件锁的情况下合并磁盘最新状态与内存待落盘记录。
func (s *StateStore) reloadLocked() error {
	diskSeen, err := readStateFile(s.path)
	if err != nil {
		return err
	}
	s.seen = mergeSeen(diskSeen, s.pending)
	return nil
}

// Save 加锁并原子保存去重状态到磁盘。
func (s *StateStore) Save() error { return s.saveWithContext(context.Background()) }

// saveWithContext 在 ctx 控制下获取文件锁并执行保存。
func (s *StateStore) saveWithContext(ctx context.Context) error {
	lock, err := acquireFileLock(ctx, s.lockPath(), defaultLockTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()
	return s.saveLocked()
}

// saveLocked 在已持有文件锁的情况下合并并原子写入状态文件（0600）。
func (s *StateStore) saveLocked() error {
	diskSeen, err := readStateFile(s.path)
	if err != nil {
		return err
	}
	merged := mergeSeen(diskSeen, s.pending)
	raw, err := json.MarshalIndent(merged, "", "  ")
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

// Run 启动轻量级收件箱轮询循环；Once 为 true 时仅执行一轮后返回。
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

// pollOnce 执行单轮收件箱拉取、去重、弹出通知与落盘。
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

// FormatNotification 将审批工单格式化为桌面通知标题与正文。
func FormatNotification(t approval.Ticket) (string, string) {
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
// ticketID 提取工单的去重标识，优先使用 MessageID。
func ticketID(t approval.Ticket) string {
	if id := strings.TrimSpace(t.MessageID); id != "" {
		return id
	}
	return strings.TrimSpace(t.FlowID)
}
