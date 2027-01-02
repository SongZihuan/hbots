package service

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Service 提供带角色展开路由的收件箱持久化与出站 Webhook 异步投递服务。
type Service struct {
	db           *sql.DB
	client       *http.Client
	timeout      time.Duration
	maxRetries   uint
	retryInitial time.Duration
	hooks        []WebhookConfig
	key          []byte
	headersKey   []byte
	resolve      RoleResolver
	onFail       func(WebhookFailure)
	mu           sync.Mutex
	queue        []Item
	wake         chan struct{}
}

// Open 校验配置并打开 SQLite 通知与收件箱服务。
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
	key, err := deriveWebhookKey(cfg.WebhookKey)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	headersKey, err := deriveWebhookHeadersKey(cfg.WebhookKey)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Service{db: db, key: key, headersKey: headersKey, client: client, timeout: timeout, maxRetries: uint(cmp.Or(cfg.WebhookMaxRetries, 3)), retryInitial: cmp.Or(cfg.WebhookRetryInitialInterval, 200*time.Millisecond), hooks: hooks, resolve: cfg.RoleResolver, onFail: cfg.OnWebhookError, wake: make(chan struct{}, 1)}, nil
}

// Close 关闭底层 SQLite 连接。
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

// Notify 向目标发送不带可执行按钮的通知消息。
func (s *Service) Notify(ctx context.Context, to, kind string, payload map[string]any) error {
	return s.Send(ctx, Message{To: to, Kind: kind, Payload: payload})
}

// Send 路由并持久化一条通知消息，在存在匹配 Webhook 时入队唤醒后台投递。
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
	actions, actionErr := normalizeActions(msg.Actions)
	if err = cmp.Or(err, cloneErr, actionErr); err != nil {
		return err
	}
	stored, err := s.insert(ctx, to, kind, role, roleInbox, users, payload, actions)
	if err != nil {
		return err
	}
	if len(stored) == 0 {
		if role == "" || s.resolve == nil {
			return nil
		}
		stored = []Item{{Seq: time.Now().UnixNano(), To: to, Role: role, Kind: kind, Payload: payload, Actions: actions}}
	}
	if len(s.hooks) == 0 && !s.hasDynamic(ctx, to, stored) {
		return nil
	}
	stored[0].lead = true
	s.mu.Lock()
	s.queue = append(s.queue, stored...)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// route 解析目标地址为用户列表或共享角色收件箱。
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
	return uniqueIDs(ids), role, false, err
}

// uniqueIDs 去除空白并保持原始顺序地对 ID 列表去重。
func uniqueIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
