// Package notify is the notification and inbox subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package notify

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Config struct {
	DBPath         string
	Webhooks       []WebhookConfig
	HTTPClient     *http.Client
	WebhookTimeout time.Duration
	RoleResolver   RoleResolver
	OnWebhookError func(WebhookFailure)
}

type WebhookConfig struct{ URL string }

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

type diskState struct {
	NextSeq int64  `json:"next_seq"`
	Items   []Item `json:"items"`
}

type Service struct {
	path    string
	client  *http.Client
	timeout time.Duration
	hooks   []WebhookConfig
	resolve RoleResolver
	onFail  func(WebhookFailure)
	mu      sync.Mutex
	state   diskState
	queue   []Item
	wake    chan struct{}
}

func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.WebhookTimeout < 0 {
		return fmt.Errorf("webhook_timeout must be >= 0, got %s", c.WebhookTimeout)
	}
	for i, hook := range c.Webhooks {
		if strings.TrimSpace(hook.URL) == "" {
			return fmt.Errorf("webhooks[%d].url is required", i)
		}
	}
	return nil
}

func Open(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	state, err := loadState(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	timeout := cmp.Or(cfg.WebhookTimeout, 10*time.Second)
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Service{path: cfg.DBPath, client: client, timeout: timeout, hooks: append([]WebhookConfig(nil), cfg.Webhooks...), resolve: cfg.RoleResolver, onFail: cfg.OnWebhookError, state: state, wake: make(chan struct{}, 1)}, nil
}

func (s *Service) Notify(ctx context.Context, to, kind string, payload map[string]any) error {
	return s.Send(ctx, Message{To: to, Kind: kind, Payload: payload})
}

func (s *Service) Send(ctx context.Context, msg Message) error {
	to, kind := strings.TrimSpace(msg.To), strings.TrimSpace(msg.Kind)
	users, role, roleInbox, err := s.route(ctx, to)
	if err != nil {
		return err
	}
	var stored []Item
	if err := s.commit(func(st *diskState) error {
		add := func(userID, itemRole string) {
			st.NextSeq++
			item := Item{Seq: st.NextSeq, To: to, UserID: userID, Role: itemRole, Kind: kind, Payload: clonePayload(msg.Payload)}
			st.Items = append(st.Items, item)
			stored = append(stored, item)
		}
		if roleInbox {
			add("", role)
		}
		for _, userID := range users {
			add(userID, role)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(s.hooks) == 0 {
		return nil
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

func (s *Service) List(_ context.Context, q ListQuery) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Item, 0)
	for _, item := range s.state.Items {
		if item.Seq > q.SinceSeq && (q.UserID == "" || item.UserID == q.UserID) && (q.Role == "" || item.Role == q.Role) {
			item.Payload = clonePayload(item.Payload)
			out = append(out, item)
		}
	}
	return out, nil
}

func (s *Service) MarkRead(_ context.Context, to string, seqs ...int64) error {
	to = strings.TrimSpace(to)
	want := map[int64]struct{}{}
	for _, seq := range seqs {
		want[seq] = struct{}{}
	}
	return s.commit(func(st *diskState) error {
		for i := range st.Items {
			if _, ok := want[st.Items[i].Seq]; ok && owns(st.Items[i], to) {
				st.Items[i].Read = true
			}
		}
		return nil
	})
}

func (s *Service) Run(ctx context.Context) error {
	for {
		s.drain(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-s.wake:
		}
	}
}

func (s *Service) drain(ctx context.Context) {
	for ctx.Err() == nil {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			return
		}
		item := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		body, _ := json.Marshal(item)
		for _, hook := range s.hooks {
			if err := s.post(ctx, hook.URL, body); err != nil && s.onFail != nil {
				s.onFail(WebhookFailure{URL: hook.URL, To: item.To, Kind: item.Kind, Error: err.Error()})
			}
		}
	}
}

func (s *Service) post(ctx context.Context, rawURL string, body []byte) error {
	reqCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rawURL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook status %d", resp.StatusCode)
	}
	return nil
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

func (s *Service) commit(mutate func(*diskState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneState(s.state)
	if err := mutate(&next); err != nil {
		return err
	}
	if err := checkState(next); err != nil {
		return err
	}
	if err := saveState(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func owns(item Item, to string) bool {
	to = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(to, "user:"), "role:"))
	if item.UserID != "" {
		return item.UserID == to
	}
	return to != "" && (item.Role == to || item.To == to || item.To == "role:"+to)
}

func checkState(st diskState) error {
	var prev int64
	for _, item := range st.Items {
		if item.Seq <= prev || item.To == "" || item.Kind == "" || item.Seq > st.NextSeq {
			return fmt.Errorf("invalid inbox item")
		}
		prev = item.Seq
	}
	return nil
}

func cloneState(st diskState) diskState {
	return diskState{NextSeq: st.NextSeq, Items: append([]Item(nil), st.Items...)}
}

func clonePayload(in map[string]any) map[string]any {
	raw, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func loadState(path string) (diskState, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return diskState{}, nil
	}
	var state diskState
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	return state, err
}

func saveState(path string, state diskState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	err = os.Chmod(tmp, 0o600)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
