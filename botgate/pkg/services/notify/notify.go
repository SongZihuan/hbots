package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

const (
	defaultInboxDBPath    = "./data/inbox.db"
	defaultMaxAttempts    = 3
	defaultInitialBackoff = 200 * time.Millisecond
	defaultMaxBackoff     = 2 * time.Second
	defaultHTTPTimeout    = 10 * time.Second
)

// Recipient describes where an outbound notification should be delivered.
// WebhookURL comes from identity ChannelConfig["webhook_url"] or plugin config.
type Recipient struct {
	ID          string
	ChannelType string
	WebhookURL  string
}

// Notice is a generic outbound notification plus inbox event.
type Notice struct {
	To        string
	Kind      string
	Payload   map[string]any
	Recipient Recipient
}

// ApprovalNotice is a gateway-generated, tamper-resistant human approval push.
type ApprovalNotice struct {
	To        string
	WorkID    string
	RunID     string
	Pipeline  string
	Assignee  string
	Prompt    string
	Params    map[string]any
	Fields    map[string]string
	ActionURL string
	Recipient Recipient
}

// DeliveryResult reports inbox persistence and outbound push outcome.
type DeliveryResult struct {
	MessageID string
	Kind      string
	Payload   map[string]any
	Delivered bool
	InboxOnly bool
	Attempts  int
}

// SleepFunc waits for backoff or returns when ctx is cancelled.
type SleepFunc func(ctx context.Context, d time.Duration) error

// Config configures the standalone notify service.
type Config struct {
	InboxDBPath     string
	HumanWebhookURL string
	SigningSecret   string
	ActionBaseURL   string
	HTTPClient      *http.Client
	MaxAttempts     int
	InitialBackoff  time.Duration
	MaxBackoff      time.Duration
	Sleep           SleepFunc
}

// Service delivers signed outbound webhooks and persists pull-mode inbox events.
type Service struct {
	cfg      Config
	inbox    *channel.Service
	adapters map[string]Adapter
	client   *http.Client
}

// Message aliases the channel inbox record reused for pull-mode Query.
type Message = channel.Message

// New constructs a notify Service. Call Open before Send/QueryInbox.
func New(cfg Config) *Service {
	if strings.TrimSpace(cfg.InboxDBPath) == "" {
		cfg.InboxDBPath = defaultInboxDBPath
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultMaxAttempts
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultInitialBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepContext
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: defaultHTTPTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Service{
		cfg:      cfg,
		inbox:    channel.New(cfg.InboxDBPath),
		adapters: defaultAdapters(),
		client:   client,
	}
}

// Open opens the reused channel inbox (and SSE hub).
func (s *Service) Open() error {
	return s.inbox.Open()
}

// Close closes the reused channel inbox.
func (s *Service) Close() error {
	return s.inbox.Close()
}

// Inbox exposes the underlying channel service for SSE reuse by hosts.
func (s *Service) Inbox() *channel.Service { return s.inbox }

// HasAdapter reports whether name is a registered outbound adapter.
func (s *Service) HasAdapter(name string) bool {
	_, ok := s.adapters[normalizeAdapterName(name)]
	return ok
}

// Send persists an inbox event and, when a webhook URL is configured, pushes a signed POST.
func (s *Service) Send(ctx context.Context, notice Notice) (*DeliveryResult, error) {
	if strings.TrimSpace(notice.To) == "" {
		return nil, fmt.Errorf("notify.send requires 'to' target id")
	}
	kind := notice.Kind
	if kind == "" {
		kind = "message"
	}
	payload := redactMap(notice.Payload)
	return s.deliver(ctx, notice.To, kind, payload, notice.Recipient)
}

// NotifyApproval writes a structured approval event and pushes it to the human webhook.
func (s *Service) NotifyApproval(ctx context.Context, notice ApprovalNotice) (*DeliveryResult, error) {
	if strings.TrimSpace(notice.To) == "" {
		return nil, fmt.Errorf("notify.approval requires 'to' target id")
	}
	if strings.TrimSpace(notice.WorkID) == "" {
		return nil, fmt.Errorf("notify.approval requires 'work_id'")
	}
	actionURL := notice.ActionURL
	if actionURL == "" {
		actionURL = s.cfg.ActionBaseURL
	}
	assignee := notice.Assignee
	if assignee == "" {
		assignee = notice.To
	}
	fields := notice.Fields
	if fields == nil {
		fields = map[string]string{}
	}
	payload := map[string]any{
		"work_id":  notice.WorkID,
		"run_id":   notice.RunID,
		"pipeline": notice.Pipeline,
		"assignee": assignee,
		"prompt":   notice.Prompt,
		"params":   redactMap(notice.Params),
		"fields":   fields,
		"action": map[string]any{
			"type":     "work.reply",
			"pipeline": "work.reply",
			"work_id":  notice.WorkID,
			"url":      actionURL,
		},
	}
	recipient := notice.Recipient
	if recipient.WebhookURL == "" {
		recipient.WebhookURL = s.cfg.HumanWebhookURL
	}
	if recipient.ID == "" {
		recipient.ID = notice.To
	}
	return s.deliver(ctx, notice.To, "approval_requested", payload, recipient)
}

// QueryInbox returns events addressed to actorID after the optional cursor.
func (s *Service) QueryInbox(ctx context.Context, actorID, afterID string, limit int) ([]*Message, error) {
	if strings.TrimSpace(actorID) == "" {
		return nil, gate.ErrUnauthorized
	}
	return s.inbox.List(ctx, actorID, afterID, limit)
}

func (s *Service) deliver(ctx context.Context, to, kind string, payload map[string]any, recipient Recipient) (*DeliveryResult, error) {
	msg, err := s.inbox.Send(ctx, to, kind, payload)
	if err != nil {
		return nil, err
	}
	result := &DeliveryResult{MessageID: msg.ID, Kind: kind, Payload: payload, InboxOnly: true}

	webhookURL := strings.TrimSpace(recipient.WebhookURL)
	if webhookURL == "" {
		log.Printf("[notify.send -> %s] kind=%s id=%s inbox_only=true", to, kind, msg.ID)
		return result, nil
	}

	envelope := map[string]any{
		"id":      msg.ID,
		"to":      to,
		"kind":    kind,
		"payload": payload,
	}
	adapterName := normalizeAdapterName(recipient.ChannelType)
	adapter, ok := s.adapters[adapterName]
	if !ok {
		return result, fmt.Errorf("unknown notify adapter %q", adapterName)
	}
	body, contentType, err := adapter.BuildBody(envelope)
	if err != nil {
		return result, err
	}

	attempts, err := s.postWithRetry(ctx, webhookURL, contentType, body)
	result.Attempts = attempts
	if err != nil {
		log.Printf("[notify.send -> %s] kind=%s id=%s delivered=false attempts=%d", to, kind, msg.ID, attempts)
		return result, err
	}
	result.Delivered = true
	result.InboxOnly = false
	log.Printf("[notify.send -> %s] kind=%s id=%s delivered=true attempts=%d", to, kind, msg.ID, attempts)
	return result, nil
}

func (s *Service) postWithRetry(ctx context.Context, webhookURL, contentType string, body []byte) (int, error) {
	var lastErr error
	backoff := s.cfg.InitialBackoff
	for attempt := 1; attempt <= s.cfg.MaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return attempt - 1, err
		}
		retry, err := s.postOnce(ctx, webhookURL, contentType, body)
		if err == nil {
			return attempt, nil
		}
		lastErr = err
		if !retry || attempt == s.cfg.MaxAttempts {
			return attempt, lastErr
		}
		if sleepErr := s.cfg.Sleep(ctx, backoff); sleepErr != nil {
			return attempt, sleepErr
		}
		backoff *= 2
		if backoff > s.cfg.MaxBackoff {
			backoff = s.cfg.MaxBackoff
		}
	}
	return s.cfg.MaxAttempts, lastErr
}

func (s *Service) postOnce(ctx context.Context, webhookURL, contentType string, body []byte) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	if contentType == "" {
		contentType = "application/json"
	}
	req.Header.Set("Content-Type", contentType)
	if s.cfg.SigningSecret != "" {
		req.Header.Set(SignatureHeader, SignPayload(s.cfg.SigningSecret, body))
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return true, fmt.Errorf("notify webhook request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return false, fmt.Errorf("notify webhook redirected with HTTP %d", resp.StatusCode)
	}
	retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	return retry, fmt.Errorf("notify webhook returned HTTP %d", resp.StatusCode)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// CanonicalEnvelope is exported for tests and adapters that need the signed JSON shape.
func CanonicalEnvelope(id, to, kind string, payload map[string]any) ([]byte, error) {
	return json.Marshal(map[string]any{
		"id":      id,
		"to":      to,
		"kind":    kind,
		"payload": redactMap(payload),
	})
}
