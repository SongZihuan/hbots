package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gen2brain/beeep"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
)

// 守护进程默认流水线名、测试通知文案与关闭时游标刷新超时常量。
const (
	DefaultPipeline    = approval.DefaultNotifyPipeline
	defaultTestTitle   = "HBots 测试通知"
	defaultTestBody    = "hbots client daemon 桌面通知工作正常"
	cursorFlushTimeout = 2 * time.Second
)

// beeepOnce 确保 beeep 应用名只初始化一次，executablePath 便于测试替换。
var (
	beeepOnce      sync.Once
	executablePath = os.Executable
)

// BeeepNotifier 通过纯 Go 的 beeep（无 CGO）弹出原生桌面通知。
type BeeepNotifier struct{}

// Notify 调用系统原生通知接口展示标题与正文。
func (BeeepNotifier) Notify(ctx context.Context, title, body string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	beeepOnce.Do(func() { beeep.AppName = "HBots" })
	return beeep.Notify(stripNUL(title), stripNUL(body), "")
}

// InboxItem 复导出 [approval.InboxItem]。
type InboxItem = approval.InboxItem

// InboxAction 复导出 [approval.InboxAction]。
type InboxAction = approval.InboxAction

// InboxClient 复导出 [approval.InboxClient]。
type InboxClient = approval.InboxClient

// HTTPInboxClient 复导出 [approval.HTTPInboxClient]。
type HTTPInboxClient = approval.HTTPInboxClient

// CredentialResolver 在每轮轮询前重新加载当前服务端地址与用户令牌。
type CredentialResolver func() (serverURL, token string, err error)

// PullerFactory 为指定的服务端地址与用户令牌构造 [InboxClient]。
type PullerFactory func(serverURL, token string) InboxClient

// ServiceStatus 是 daemon.sock 的 GET /status 与 `daemon status` 返回的状态载荷。
type ServiceStatus struct {
	OK         bool      `json:"ok"`
	State      string    `json:"state"`
	PID        int       `json:"pid,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	LastPollAt time.Time `json:"last_poll_at,omitzero"`
	Cursor     int64     `json:"cursor"`
	LastError  string    `json:"last_error,omitempty"`
	SocketPath string    `json:"socket_path,omitempty"`
	StatePath  string    `json:"state_path,omitempty"`
	ServerURL  string    `json:"server_url,omitempty"`
	Interval   string    `json:"interval,omitempty"`
	Version    string    `json:"version,omitempty"`
}

// daemonVersion 保存 /status 报告的守护进程版本号。
var daemonVersion = "0.0.0-dev"

// SetVersion 设置控制面 /status 返回的构建版本号。
func SetVersion(v string) {
	if trimmed := strings.TrimSpace(v); trimmed != "" {
		daemonVersion = trimmed
	}
}

// TestRequest 描述 POST /test 的可选自定义通知标题与正文。
type TestRequest struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

// TestResult 描述 POST /test 的发送结果。
type TestResult struct {
	OK    bool   `json:"ok"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// ServiceOptions 配置带控制套接字的常驻通知守护进程。
type ServiceOptions struct {
	Puller             InboxClient
	PullerFactory      PullerFactory
	CredentialResolver CredentialResolver
	Notifier           Notifier
	SocketPath         string
	StatePath          string
	ServerURL          string
	Token              string
	Interval           time.Duration
	Stderr             io.Writer
}

// SpawnOptions 配置在后台拉起通知守护进程所需的参数。
type SpawnOptions struct {
	ConfigPath, ServerURL, Token, SocketPath, StatePath, Pipeline, To string
	TokenSet                                                          bool
	Interval, Timeout                                                 time.Duration
}

// DefaultSocketPath 返回默认的守护进程控制套接字路径 ~/.hbots/daemon.sock。
func DefaultSocketPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hbots", "daemon.sock"), nil
}

// CursorScopeKey 返回 (serverURL, token) 组合对应的 SHA-256 十六进制分桶键；
// daemon-state.json 绝不写入明文令牌。
func CursorScopeKey(serverURL, token string) string {
	u := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	t := strings.TrimSpace(token)
	sum := sha256.Sum256([]byte(u + "\x00" + t))
	return hex.EncodeToString(sum[:])
}

// normalizeScopeKey 规范化游标作用域键，空值时回退到空凭据作用域。
func normalizeScopeKey(scopeKey string) string {
	if s := strings.TrimSpace(scopeKey); s != "" {
		return s
	}
	return CursorScopeKey("", "")
}

// cursorState 表示持久化在 daemon-state.json 中的分作用域游标映射。
type cursorState struct {
	ClientCursors map[string]int64 `json:"client_cursors"`
}

// readCursorState 读取并校验磁盘上的分作用域游标映射。
func readCursorState(path string) (map[string]int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]int64{}, nil
		}
		return nil, err
	}
	var state cursorState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("解析游标状态文件失败: %w", err)
	}
	for _, v := range state.ClientCursors {
		if v < 0 {
			return nil, fmt.Errorf("无效的游标位置: %d", v)
		}
	}
	if state.ClientCursors == nil {
		return map[string]int64{}, nil
	}
	return state.ClientCursors, nil
}

// LoadCursor 从 daemon-state.json 读取指定 scopeKey 保存的游标位置。
func LoadCursor(path, scopeKey string) (int64, error) {
	cursors, err := readCursorState(path)
	if err != nil {
		return 0, err
	}
	return cursors[normalizeScopeKey(scopeKey)], nil
}

// SaveCursor 以 0600 权限原子更新 daemon-state.json 中指定 scopeKey 的游标位置。
func SaveCursor(path, scopeKey string, cursor int64) error {
	return SaveCursorContext(context.Background(), path, scopeKey, cursor)
}

// SaveCursorContext 在 ctx 控制下加锁并原子更新 daemon-state.json 中的游标位置（0600）。
func SaveCursorContext(ctx context.Context, path, scopeKey string, cursor int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if cursor < 0 {
		return fmt.Errorf("无效的游标位置: %d", cursor)
	}
	scopeKey = normalizeScopeKey(scopeKey)
	lock, err := acquireFileLock(ctx, path+".lock", defaultLockTimeout)
	if err != nil {
		return fmt.Errorf("获取状态文件锁失败: %w", err)
	}
	defer func() { _ = lock.Unlock() }()

	cursors, err := readCursorState(path)
	if err != nil {
		return err
	}
	cursors[scopeKey] = cursor
	raw, err := json.MarshalIndent(cursorState{ClientCursors: cursors}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(path, append(raw, '\n'))
}

// writeFileAtomic0600 创建私有父目录并以 0600 权限原子写入目标文件。
func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hbots-tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err = chmodUnix(name, stateFileMode); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err == nil {
		err = chmodUnix(path, stateFileMode)
	}
	return err
}

// ensurePrivateDir 确保父目录存在并在新建或为 .hbots 时收紧权限为 0700。
func ensurePrivateDir(dir string) error {
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) || filepath.Base(dir) == ".hbots" {
		return chmodUnix(dir, stateDirMode)
	}
	return nil
}

// RunService 在当前进程中启动带 localipc 控制套接字、单实例锁与“先弹后落”游标策略的通知守护进程。
func RunService(ctx context.Context, opts ServiceOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Puller == nil && opts.PullerFactory == nil {
		return fmt.Errorf("缺少 notify 收件箱拉取器")
	}
	if opts.Interval == 0 {
		opts.Interval = DefaultInterval
	} else if opts.Interval < 0 {
		return fmt.Errorf("轮询间隔必须大于 0")
	}
	if opts.Notifier == nil {
		opts.Notifier = BeeepNotifier{}
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	var err error
	if opts.SocketPath = strings.TrimSpace(opts.SocketPath); opts.SocketPath == "" {
		if opts.SocketPath, err = DefaultSocketPath(); err != nil {
			return err
		}
	}
	if opts.StatePath = strings.TrimSpace(opts.StatePath); opts.StatePath == "" {
		if opts.StatePath, err = DefaultStatePath(); err != nil {
			return err
		}
	}

	var mu sync.Mutex
	startedAt := time.Now().UTC()
	// beeepOnce 确保 beeep 应用名只初始化一次，executablePath 便于测试替换。
var (
		cursor           int64
		lastPollAt       time.Time
		lastErr          string
		currentServerURL = strings.TrimRight(strings.TrimSpace(opts.ServerURL), "/")
		currentToken     = strings.TrimSpace(opts.Token)
	)

	pollCtx, pollCancel := context.WithCancel(ctx)
	defer pollCancel()
	saveCtx, saveCancel := context.WithCancel(context.Background())
	defer saveCancel()
	pollDone := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("POST /test", func(w http.ResponseWriter, r *http.Request) {
		var req TestRequest
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		}
		title, body := cmp.Or(strings.TrimSpace(req.Title), defaultTestTitle), cmp.Or(strings.TrimSpace(req.Body), defaultTestBody)
		w.Header().Set("Content-Type", "application/json")
		if err := opts.Notifier.Notify(r.Context(), title, body); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(TestResult{OK: true, Title: title, Body: body})
	})

	ipc, err := localipc.Listen(localipc.Options{
		SocketPath: opts.SocketPath,
		Handler:    mux,
		StatusFunc: func() any {
			mu.Lock()
			defer mu.Unlock()
			return ServiceStatus{
				OK: true, State: "running", PID: os.Getpid(), StartedAt: startedAt,
				LastPollAt: lastPollAt, Cursor: cursor, LastError: lastErr,
				SocketPath: opts.SocketPath, StatePath: opts.StatePath,
				ServerURL: currentServerURL, Interval: opts.Interval.String(),
				Version: daemonVersion,
			}
		},
		OnShutdown: func(shutdownCtx context.Context) error {
			pollCancel()
			flushTimer := time.NewTimer(cursorFlushTimeout)
			defer flushTimer.Stop()
			select {
			case <-pollDone:
				saveCancel()
				return nil
			case <-flushTimer.C:
				saveCancel()
			case <-shutdownCtx.Done():
				saveCancel()
			}
			select {
			case <-pollDone:
			case <-shutdownCtx.Done():
			}
			return nil
		},
	})
	if err != nil {
		return err
	}

	// 仅在取得单实例锁后再加载初始游标，避免并发重启读到旧实例尚未刷盘的游标。
	// beeepOnce 确保 beeep 应用名只初始化一次，executablePath 便于测试替换。
var (
		activeScope    string
		activePuller   InboxClient
		lastKnownToken = currentToken
		lastLoggedErr  string
	)
	buildPuller := func(sURL, tok string) InboxClient {
		if opts.PullerFactory != nil {
			return opts.PullerFactory(sURL, tok)
		}
		return opts.Puller
	}
	logErr := func(line string) {
		if line == "" || line == lastLoggedErr {
			return
		}
		lastLoggedErr = line
		_, _ = fmt.Fprintf(opts.Stderr, "daemon: %s\n", line)
	}
	if opts.CredentialResolver == nil {
		initialScope := CursorScopeKey(currentServerURL, currentToken)
		loaded, loadErr := LoadCursor(opts.StatePath, initialScope)
		if loadErr != nil {
			close(pollDone)
			_ = ipc.Close()
			return loadErr
		}
		activeScope = initialScope
		activePuller = buildPuller(currentServerURL, currentToken)
		mu.Lock()
		cursor = loaded
		mu.Unlock()
	} else if sURL, tok, credErr := opts.CredentialResolver(); credErr == nil {
		sURL = strings.TrimRight(strings.TrimSpace(sURL), "/")
		tok = strings.TrimSpace(tok)
		if tok != "" {
			lastKnownToken = tok
		}
		if sURL != "" && tok != "" {
			initialScope := CursorScopeKey(sURL, tok)
			loaded, loadErr := LoadCursor(opts.StatePath, initialScope)
			if loadErr != nil {
				close(pollDone)
				_ = ipc.Close()
				return loadErr
			}
			activeScope = initialScope
			activePuller = buildPuller(sURL, tok)
			mu.Lock()
			cursor = loaded
			currentServerURL = sURL
			currentToken = tok
			mu.Unlock()
		}
	}

	pollOnce := func() {
		// beeepOnce 确保 beeep 应用名只初始化一次，executablePath 便于测试替换。
var (
			scope  string
			puller InboxClient
			tok    string
			cur    int64
		)
		if opts.CredentialResolver != nil {
			sURL, resolvedTok, credErr := opts.CredentialResolver()
			now := time.Now().UTC()
			sURL = strings.TrimRight(strings.TrimSpace(sURL), "/")
			resolvedTok = strings.TrimSpace(resolvedTok)
			if resolvedTok != "" {
				lastKnownToken = resolvedTok
			}
			if credErr != nil || sURL == "" || resolvedTok == "" {
				if pollCtx.Err() != nil {
					return
				}
				mu.Lock()
				prevTok := currentToken
				mu.Unlock()
				var msg string
				switch {
				case credErr != nil:
					msg = redactTokens(credErr.Error(), resolvedTok, prevTok, lastKnownToken)
				case resolvedTok == "":
					msg = "未登录或缺少用户凭据：请先运行 hbots client login"
				default:
					msg = "缺少服务端地址：请先运行 hbots client login"
				}
				activeScope = ""
				activePuller = nil
				mu.Lock()
				lastPollAt, lastErr = now, msg
				currentServerURL, currentToken, cursor = sURL, "", 0
				mu.Unlock()
				logErr("凭据加载失败: " + msg)
				return
			}
			scope = CursorScopeKey(sURL, resolvedTok)
			if scope != activeScope || activePuller == nil {
				loaded, loadErr := LoadCursor(opts.StatePath, scope)
				if loadErr != nil {
					if pollCtx.Err() != nil {
						return
					}
					msg := fmt.Sprintf("读取游标失败: %v", loadErr)
					activeScope = ""
					activePuller = nil
					mu.Lock()
					lastPollAt, lastErr = now, msg
					currentServerURL, currentToken, cursor = sURL, resolvedTok, 0
					mu.Unlock()
					logErr(msg)
					return
				}
				activeScope = scope
				activePuller = buildPuller(sURL, resolvedTok)
				cur = loaded
				mu.Lock()
				currentServerURL, currentToken, cursor = sURL, resolvedTok, loaded
				mu.Unlock()
			} else {
				mu.Lock()
				cur = cursor
				mu.Unlock()
			}
			puller = activePuller
			tok = resolvedTok
		} else {
			scope = activeScope
			puller = activePuller
			mu.Lock()
			cur = cursor
			tok = currentToken
			mu.Unlock()
		}

		items, pullErr := puller.PullUnread(pollCtx, cur)
		now := time.Now().UTC()
		if pullErr != nil {
			if pollCtx.Err() != nil {
				return
			}
			msg := redactTokens(pullErr.Error(), tok, lastKnownToken)
			mu.Lock()
			lastPollAt, lastErr = now, msg
			mu.Unlock()
			logErr("轮询失败: " + msg)
			return
		}
		unread := make([]InboxItem, 0, len(items))
		for _, item := range items {
			if !item.Read && item.Seq > cur {
				unread = append(unread, item)
			}
		}
		slices.SortFunc(unread, func(a, b InboxItem) int { return cmp.Compare(a.Seq, b.Seq) })
		var roundErr string
		for _, item := range unread {
			if pollCtx.Err() != nil {
				return
			}
			if item.Seq <= cur {
				continue
			}
			title, body := FormatInboxItem(item)
			if err := opts.Notifier.Notify(pollCtx, title, body); err != nil {
				if pollCtx.Err() != nil {
					return
				}
				roundErr = fmt.Sprintf("发送通知失败 (seq=%d): %v", item.Seq, err)
				logErr(roundErr)
				break // 先弹成功再落游标，失败时停止本轮等待下次重试
			}
			if err := SaveCursorContext(saveCtx, opts.StatePath, scope, item.Seq); err != nil {
				roundErr = fmt.Sprintf("写入游标失败 (seq=%d): %v", item.Seq, err)
				logErr(roundErr)
				break
			}
			cur = item.Seq
			mu.Lock()
			cursor = cur
			mu.Unlock()
		}
		if roundErr == "" {
			lastLoggedErr = ""
		}
		mu.Lock()
		lastPollAt, lastErr = now, roundErr
		mu.Unlock()
	}

	go func() {
		defer close(pollDone)
		pollOnce()
		if pollCtx.Err() != nil {
			return
		}
		ticker := time.NewTicker(opts.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				if pollCtx.Err() != nil {
					return
				}
				pollOnce()
			}
		}
	}()

	return ipc.Serve(ctx)
}

// Probe 探测本机通知守护进程状态；未运行时附带返回磁盘保存的游标位置。
func Probe(ctx context.Context, socketPath, statePath, scopeKey string) (ServiceStatus, error) {
	var st ServiceStatus
	err := localipc.NewClient(socketPath, 0).DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	if errors.Is(err, localipc.ErrNotRunning) {
		var cur int64
		if statePath != "" {
			if saved, serr := LoadCursor(statePath, scopeKey); serr == nil {
				cur = saved
			}
		}
		return ServiceStatus{State: "stopped", SocketPath: socketPath, StatePath: statePath, Cursor: cur}, nil
	}
	if st.SocketPath == "" {
		st.SocketPath = socketPath
	}
	return st, err
}

// Stop 通过控制套接字请求后台通知守护进程优雅退出并等待停止完成。
func Stop(ctx context.Context, socketPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := localipc.NewClient(socketPath, 0).Stop(ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := Probe(ctx, socketPath, "", ""); err == nil && st.State == "stopped" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return fmt.Errorf("通知守护进程未能在预期时间内停止")
}

// SendTest 通过控制套接字向运行中的通知守护进程触发一条测试通知。
func SendTest(ctx context.Context, socketPath string, req TestRequest) (TestResult, error) {
	var res TestResult
	return res, localipc.NewClient(socketPath, 0).DoJSON(ctx, http.MethodPost, "/test", req, &res)
}

// Spawn 在后台分离拉起新的通知守护进程并等待其控制套接字就绪。
func Spawn(ctx context.Context, opts SpawnOptions) (ServiceStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sock, state := absPath(opts.SocketPath), absPath(opts.StatePath)
	if st, err := Probe(ctx, sock, state, ""); err == nil && st.State == "running" {
		return ServiceStatus{}, fmt.Errorf("%w: %s", localipc.ErrAlreadyRunning, sock)
	}
	exe, err := executablePath()
	if err != nil {
		return ServiceStatus{}, err
	}
	args := []string{"client", "daemon", "start", "--foreground", "--socket", sock, "--state-file", state}
	if opts.ConfigPath != "" {
		args = append(args, "--config", absPath(opts.ConfigPath))
	}
	if opts.ServerURL != "" {
		args = append(args, "--url", opts.ServerURL)
	}
	if opts.Interval > 0 {
		args = append(args, "--interval", opts.Interval.String())
	}
	if opts.Pipeline != "" {
		args = append(args, "--pipeline", opts.Pipeline)
	}
	if opts.To != "" {
		args = append(args, "--to", opts.To)
	}
	if opts.Timeout > 0 {
		args = append(args, "--timeout", opts.Timeout.String())
	}
	logDir := filepath.Dir(sock)
	if err := ensurePrivateDir(logDir); err != nil {
		return ServiceStatus{}, err
	}
	logPath := filepath.Join(logDir, "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, stateFileMode)
	if err != nil {
		return ServiceStatus{}, err
	}
	defer func() { _ = logFile.Close() }()
	if err := chmodUnix(logPath, stateFileMode); err != nil {
		return ServiceStatus{}, err
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = logFile, logFile, detachSysProcAttr()
	if opts.TokenSet {
		env := make([]string, 0, len(os.Environ())+1)
		for _, kv := range os.Environ() {
			if k, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "HBOTS_TOKEN") {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = append(env, "HBOTS_TOKEN="+opts.Token)
	}
	if err := cmd.Start(); err != nil {
		return ServiceStatus{}, err
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := Probe(ctx, sock, state, ""); err == nil && st.State == "running" && st.PID == cmd.Process.Pid {
			return st, nil
		}
		select {
		case err := <-waitErr:
			if err == nil {
				return ServiceStatus{}, fmt.Errorf("守护进程在启动阶段退出")
			}
			return ServiceStatus{}, fmt.Errorf("守护进程在启动阶段退出: %w", err)
		case <-ctx.Done():
			stopSpawned(sock, cmd, waitErr)
			return ServiceStatus{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	stopSpawned(sock, cmd, waitErr)
	return ServiceStatus{}, fmt.Errorf("守护进程启动超时")
}

// stopSpawned 在启动超时或取消时停止并回收刚拉起的子进程。
func stopSpawned(sock string, cmd *exec.Cmd, waitErr <-chan error) {
	if cmd.Process != nil {
		if st, err := Probe(context.Background(), sock, "", ""); err == nil && st.PID == cmd.Process.Pid {
			_ = Stop(context.Background(), sock)
		}
		_ = cmd.Process.Kill()
	}
	select {
	case err := <-waitErr:
		_ = err
	case <-time.After(3 * time.Second):
	}
}

// FormatInboxItem 将通知条目格式化为适合桌面弹框展示的标题与正文。
func FormatInboxItem(item InboxItem) (string, string) {
	title := firstPayloadString(item.Payload, "title", "subject")
	switch {
	case title != "":
		if !strings.HasPrefix(strings.ToLower(title), "hbots") {
			title = "HBots: " + title
		}
	case firstPayloadString(item.Payload, "repo") != "":
		repo := firstPayloadString(item.Payload, "repo")
		if pr, ok := payloadInt(item.Payload, "pr_number"); ok && pr > 0 {
			title = fmt.Sprintf("HBots: %s #%d", repo, pr)
		} else {
			title = "HBots: " + repo
		}
	case strings.TrimSpace(item.Kind) != "":
		title = fmt.Sprintf("HBots 通知（%s）", strings.TrimSpace(item.Kind))
	default:
		title = "HBots 通知"
	}
	body := firstPayloadString(item.Payload, "body", "message", "summary", "text")
	if body == "" && len(item.Payload) > 0 {
		if raw, err := json.Marshal(item.Payload); err == nil {
			body = string(raw)
		}
	}
	if body == "" {
		body = strings.TrimSpace(fmt.Sprintf("#%d %s", item.Seq, item.Kind))
	}
	return stripNUL(title), stripNUL(body)
}

// firstPayloadString 按顺序从载荷映射中返回首个非空字符串值。
func firstPayloadString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// payloadInt 从载荷映射中提取整型数值。
func payloadInt(m map[string]any, key string) (int, bool) {
	switch v := m[key].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	}
	return 0, false
}

// absPath 将路径归一化为绝对路径。
func absPath(p string) string {
	if abs, err := filepath.Abs(strings.TrimSpace(p)); err == nil {
		return abs
	}
	return strings.TrimSpace(p)
}

// stripNUL 移除字符串中的空字符。
func stripNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// redactToken 将文本中的明文令牌替换为脱敏占位符。
func redactToken(s, token string) string {
	if t := strings.TrimSpace(token); t != "" {
		return strings.ReplaceAll(s, t, "<redacted>")
	}
	return s
}

// redactTokens 依次将多个候选明文令牌替换为脱敏占位符。
func redactTokens(s string, tokens ...string) string {
	for _, tok := range tokens {
		s = redactToken(s, tok)
	}
	return s
}
