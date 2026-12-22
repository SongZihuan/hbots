package notify

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v5"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
	_ "modernc.org/sqlite"
)

type Config struct {
	DBPath                      string
	Webhooks                    []WebhookConfig
	HTTPClient                  *http.Client
	WebhookTimeout              time.Duration
	WebhookMaxRetries           int
	WebhookRetryInitialInterval time.Duration
	RoleResolver                RoleResolver
	OnWebhookError              func(WebhookFailure)
}

type WebhookConfig struct {
	URL     string
	Secret  string
	Headers map[string]string
}
type RoleResolver func(context.Context, string) ([]string, error)
type Message struct {
	To, Kind string
	Payload  map[string]any
}
type Item struct {
	Seq     int64          `json:"seq"`
	To      string         `json:"to"`
	UserID  string         `json:"user_id,omitempty"`
	Role    string         `json:"role,omitempty"`
	Kind    string         `json:"kind"`
	Payload map[string]any `json:"payload,omitempty"`
	Read    bool           `json:"read"`
}
type ListQuery struct {
	UserID, Role string
	SinceSeq     int64
}
type WebhookFailure struct{ URL, To, Kind, Error string }

type Service struct {
	db           *sql.DB
	client       *http.Client
	timeout      time.Duration
	maxRetries   uint
	retryInitial time.Duration
	hooks        []WebhookConfig
	resolve      RoleResolver
	onFail       func(WebhookFailure)
	mu           sync.Mutex
	queue        []Item
	wake         chan struct{}
}

func (c Config) Validate() error {
	path := strings.TrimSpace(c.DBPath)
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "file:") || strings.Contains(path, "?") {
		return fmt.Errorf("db_path must be a local file path")
	}
	if c.WebhookTimeout < 0 {
		return fmt.Errorf("webhook_timeout must be >= 0, got %s", c.WebhookTimeout)
	}
	if c.WebhookMaxRetries < 0 {
		return fmt.Errorf("webhook_max_retries must be >= 0, got %d", c.WebhookMaxRetries)
	}
	if c.WebhookRetryInitialInterval < 0 {
		return fmt.Errorf("webhook_retry_initial_interval must be >= 0, got %s", c.WebhookRetryInitialInterval)
	}
	for i, hook := range c.Webhooks {
		if strings.TrimSpace(hook.URL) == "" {
			return fmt.Errorf("webhooks[%d].url is required", i)
		}
		if hook.Secret != "" {
			if _, err := standardwebhooks.NewWebhook(hook.Secret); err != nil {
				return fmt.Errorf("webhooks[%d].secret: %w", i, err)
			}
		}
	}
	return nil
}

func Open(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	db, err := openDB(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	timeout := cmp.Or(cfg.WebhookTimeout, 10*time.Second)
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	hooks := make([]WebhookConfig, len(cfg.Webhooks))
	for i, hook := range cfg.Webhooks {
		hook.Headers = maps.Clone(hook.Headers)
		hooks[i] = hook
	}
	return &Service{db: db, client: client, timeout: timeout, maxRetries: uint(cmp.Or(cfg.WebhookMaxRetries, 3)), retryInitial: cmp.Or(cfg.WebhookRetryInitialInterval, 200*time.Millisecond), hooks: hooks, resolve: cfg.RoleResolver, onFail: cfg.OnWebhookError, wake: make(chan struct{}, 1)}, nil
}

func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	db := s.db
	s.db = nil
	if db == nil {
		return nil
	}
	return db.Close()
}

func (s *Service) Notify(ctx context.Context, to, kind string, payload map[string]any) error {
	return s.Send(ctx, Message{To: to, Kind: kind, Payload: payload})
}

func (s *Service) Send(ctx context.Context, msg Message) error {
	to, kind := strings.TrimSpace(msg.To), strings.TrimSpace(msg.Kind)
	if to == "" || kind == "" {
		return fmt.Errorf("to and kind are required")
	}
	users, role, roleInbox, err := s.route(ctx, to)
	var payload map[string]any
	raw, cloneErr := json.Marshal(msg.Payload)
	if cloneErr == nil {
		cloneErr = json.Unmarshal(raw, &payload)
	}
	if err = cmp.Or(err, cloneErr); err != nil {
		return err
	}
	stored, err := s.insert(ctx, to, kind, role, roleInbox, users, payload)
	if err != nil || len(s.hooks) == 0 {
		return err
	}
	s.mu.Lock()
	s.queue = append(s.queue, stored...)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

func (s *Service) List(ctx context.Context, q ListQuery) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("notify closed")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, recipient, user_id, role, kind, payload, read FROM inbox WHERE seq > ? AND (? = '' OR user_id = ?) AND (? = '' OR role = ?) ORDER BY seq`, q.SinceSeq, q.UserID, q.UserID, q.Role, q.Role)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Item, 0)
	for rows.Next() {
		var item Item
		var raw string
		if err := rows.Scan(&item.Seq, &item.To, &item.UserID, &item.Role, &item.Kind, &raw, &item.Read); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item.Payload); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Service) MarkRead(ctx context.Context, to string, seqs ...int64) error {
	to = strings.TrimSpace(to)
	if len(seqs) == 0 || to == "" {
		return nil
	}
	args := make([]any, 0, len(seqs)+2)
	for _, seq := range seqs {
		args = append(args, seq)
	}
	where, extra := "seq IN ("+strings.TrimSuffix(strings.Repeat("?,", len(seqs)), ",")+")", []any{to, to}
	if id, ok := strings.CutPrefix(to, "user:"); ok {
		where, extra = where+" AND user_id != '' AND user_id = ?", []any{strings.TrimSpace(id)}
	} else if role, ok := strings.CutPrefix(to, "role:"); ok {
		where, extra = where+" AND user_id = '' AND role = ?", []any{strings.TrimSpace(role)}
	} else {
		where += " AND ((user_id != '' AND user_id = ?) OR (user_id = '' AND role = ?))"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("notify closed")
	}
	_, err := s.db.ExecContext(ctx, "UPDATE inbox SET read = 1 WHERE "+where, append(args, extra...)...)
	return err
}

func (s *Service) Run(ctx context.Context) error {
	for {
		for ctx.Err() == nil {
			s.mu.Lock()
			if len(s.queue) == 0 {
				s.mu.Unlock()
				break
			}
			item := s.queue[0]
			s.queue = s.queue[1:]
			s.mu.Unlock()
			body, _ := json.Marshal(item)
			for _, hook := range s.hooks {
				if err := s.post(ctx, hook, item, body); err != nil && s.onFail != nil {
					s.onFail(WebhookFailure{URL: hook.URL, To: item.To, Kind: item.Kind, Error: err.Error()})
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.wake:
		}
	}
}

func (s *Service) post(ctx context.Context, hook WebhookConfig, item Item, body []byte) error {
	bo := backoff.NewExponentialBackOff()
	bo.InitialInterval = s.retryInitial
	_, err := backoff.Retry(ctx, func() (struct{}, error) {
		err := s.deliver(ctx, hook, item, body)
		if err == nil {
			return struct{}{}, nil
		}
		if !retryable(err) {
			return struct{}{}, backoff.Permanent(err)
		}
		return struct{}{}, err
	}, backoff.WithBackOff(bo), backoff.WithMaxTries(s.maxRetries+1), backoff.WithMaxElapsedTime(0))
	return err
}

func (s *Service) deliver(ctx context.Context, hook WebhookConfig, item Item, body []byte) error {
	reqCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hook.URL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	for key, value := range hook.Headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", "application/json")
	if hook.Secret != "" {
		wh, err := standardwebhooks.NewWebhook(hook.Secret)
		if err != nil {
			return err
		}
		msgID, now := strconv.FormatInt(item.Seq, 10), time.Now()
		sig, err := wh.Sign(msgID, now, body)
		if err != nil {
			return err
		}
		req.Header.Set(standardwebhooks.HeaderWebhookID, msgID)
		req.Header.Set(standardwebhooks.HeaderWebhookTimestamp, strconv.FormatInt(now.Unix(), 10))
		req.Header.Set(standardwebhooks.HeaderWebhookSignature, sig)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return statusError(resp.StatusCode)
	}
	return nil
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("webhook status %d", e) }

func retryable(err error) bool {
	if code, ok := err.(statusError); ok {
		return code == 429 || code >= 500
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func (s *Service) route(ctx context.Context, to string) ([]string, string, bool, error) {
	if id, ok := strings.CutPrefix(to, "user:"); ok {
		if id = strings.TrimSpace(id); id == "" {
			return nil, "", false, fmt.Errorf("user id is required")
		}
		return []string{id}, "", false, nil
	}
	role, ok := strings.CutPrefix(to, "role:")
	if !ok {
		return []string{to}, "", false, nil
	}
	if role = strings.TrimSpace(role); role == "" {
		return nil, "", false, fmt.Errorf("role is required")
	}
	if s.resolve == nil {
		return nil, role, true, nil
	}
	ids, err := s.resolve(ctx, role)
	return ids, role, false, err
}

func (s *Service) insert(ctx context.Context, to, kind, role string, roleInbox bool, users []string, payload map[string]any) ([]Item, error) {
	raw, err := json.Marshal(payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || s.db == nil {
		return nil, cmp.Or(err, fmt.Errorf("notify closed"))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var stored []Item
	add := func(userID string) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO inbox(recipient, user_id, role, kind, payload) VALUES(?, ?, ?, ?, ?)`, to, userID, role, kind, string(raw))
		if err != nil {
			return err
		}
		seq, err := res.LastInsertId()
		stored = append(stored, Item{Seq: seq, To: to, UserID: userID, Role: role, Kind: kind, Payload: payload})
		return err
	}
	if roleInbox {
		users = []string{""}
	}
	for _, userID := range users {
		if err := add(userID); err != nil {
			return nil, err
		}
	}
	return stored, tx.Commit()
}

func openDB(path string) (*sql.DB, error) {
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = chmodStore(path)
	}
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS inbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, recipient TEXT NOT NULL, user_id TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, payload TEXT NOT NULL DEFAULT 'null', read INTEGER NOT NULL DEFAULT 0)`); err == nil {
		err = chmodStore(path)
	}
	if err != nil {
		_ = db.Close()
	}
	return db, err
}

func chmodStore(path string) error {
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	} else if !os.IsExist(err) {
		return err
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return cmp.Or(err, fmt.Errorf("db_path is a directory"))
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, 0o600); err != nil && (name == path || !os.IsNotExist(err)) {
			return err
		}
	}
	return nil
}
