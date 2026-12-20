package notify

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxBodyBytes = 1 << 20

type SleepFunc func(ctx context.Context, d time.Duration) error

type Channel interface {
	Post(ctx context.Context, rawURL string, header http.Header, body []byte) (int, []byte, error)
}
type flight struct {
	done chan struct{}
	res  DeliveryResult
}

type Config struct {
	HTTPClient                          *http.Client
	Channel                             Channel
	SigningSecret                       string
	MaxAttempts, MaxRecords             int
	InitialBackoff, MaxBackoff, Timeout time.Duration
	Sleep                               SleepFunc
	Now                                 func() time.Time
}

type Service struct {
	cfg      Config
	client   *http.Client
	adapters map[string]Adapter
	mu       sync.Mutex
	records  map[string]DeliveryResult
	order    []string
	pending  map[string]*flight
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func New(cfg Config) *Service {
	cfg.MaxAttempts = cmp.Or(cfg.MaxAttempts, 3)
	cfg.MaxRecords = cmp.Or(cfg.MaxRecords, 1024)
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = 200 * time.Millisecond
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 2 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout, CheckRedirect: noRedirect}
	} else {
		cloned := *client
		if cloned.CheckRedirect == nil {
			cloned.CheckRedirect = noRedirect
		}
		client = &cloned
	}
	return &Service{cfg: cfg, client: client, adapters: map[string]Adapter{}, records: map[string]DeliveryResult{}, pending: map[string]*flight{}}
}

func (s *Service) RegisterAdapter(adapter Adapter) error {
	if adapter == nil || strings.TrimSpace(adapter.Name()) == "" {
		return fmt.Errorf("notify adapter is required")
	}
	s.mu.Lock()
	s.adapters[strings.ToLower(strings.TrimSpace(adapter.Name()))] = adapter
	s.mu.Unlock()
	return nil
}

func (s *Service) Result(key string) (DeliveryResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, ok := s.records[strings.TrimSpace(key)]
	return res, ok
}

func (s *Service) Deliver(ctx context.Context, req DeliveryRequest) (DeliveryResult, error) {
	if strings.TrimSpace(req.URL) == "" || strings.TrimSpace(req.Message.To) == "" {
		return DeliveryResult{}, fmt.Errorf("notify deliver requires url and 'to'")
	}
	key := strings.TrimSpace(req.IdempotencyKey)
	if key != "" {
		cached, done, err := s.begin(ctx, key)
		if err != nil {
			return DeliveryResult{}, err
		}
		if done {
			return cached, nil
		}
		defer s.finish(key)
	}
	s.mu.Lock()
	adapter, ok := s.adapters[strings.ToLower(strings.TrimSpace(req.Adapter))]
	s.mu.Unlock()
	if !ok {
		var err error
		adapter, err = LookupAdapter(req.Adapter)
		if err != nil {
			return DeliveryResult{}, err
		}
	}
	body, contentType, err := adapter.BuildBody(Envelope(req.Message))
	if err != nil {
		return DeliveryResult{Adapter: adapter.Name()}, err
	}
	contentType = cmp.Or(contentType, "application/json")
	res := DeliveryResult{Adapter: adapter.Name(), Signed: s.cfg.SigningSecret != ""}
	backoff := s.cfg.InitialBackoff
	var lastErr error
	for attempt := 1; attempt <= s.cfg.MaxAttempts; attempt++ {
		res.Attempts = attempt
		if err := ctx.Err(); err != nil {
			s.store(key, res)
			return res, err
		}
		status, respBody, retry, err := s.postOnce(ctx, req, contentType, body)
		res.StatusCode, res.Body = status, respBody
		if err == nil {
			res.Delivered = true
			s.store(key, res)
			return res, nil
		}
		if ctx.Err() != nil {
			s.store(key, res)
			return res, ctx.Err()
		}
		lastErr = err
		if !retry || attempt == s.cfg.MaxAttempts {
			s.store(key, res)
			return res, lastErr
		}
		if sleepErr := s.cfg.Sleep(ctx, backoff); sleepErr != nil {
			s.store(key, res)
			return res, sleepErr
		}
		if backoff *= 2; backoff > s.cfg.MaxBackoff {
			backoff = s.cfg.MaxBackoff
		}
	}
	return res, lastErr
}

func (s *Service) postOnce(ctx context.Context, req DeliveryRequest, contentType string, body []byte) (int, []byte, bool, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	header := make(http.Header, len(req.Headers)+3)
	header.Set("Content-Type", contentType)
	for k, v := range req.Headers {
		header.Set(k, v)
	}
	if s.cfg.SigningSecret != "" {
		ts, sig := SignRequest(s.cfg.SigningSecret, body, s.cfg.Now())
		header.Set(TimestampHeader, ts)
		header.Set(SignatureHeader, sig)
	}
	if s.cfg.Channel != nil {
		status, respBody, err := s.cfg.Channel.Post(attemptCtx, req.URL, header, body)
		if err != nil && ctx.Err() != nil {
			return status, respBody, false, ctx.Err()
		}
		return classifyPost(status, respBody, err)
	}
	httpReq, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, req.URL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, false, err
	}
	httpReq.Header = header
	resp, err := s.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, false, ctx.Err()
		}
		return 0, nil, true, fmt.Errorf("notify delivery request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	return classifyPost(resp.StatusCode, respBody, nil)
}

func classifyPost(status int, body []byte, err error) (int, []byte, bool, error) {
	if err != nil {
		return status, body, true, err
	}
	if status >= 200 && status < 300 {
		return status, body, false, nil
	}
	return status, body, status == http.StatusTooManyRequests || status >= 500, fmt.Errorf("notify delivery returned HTTP %d", status)
}

func (s *Service) begin(ctx context.Context, key string) (DeliveryResult, bool, error) {
	for {
		s.mu.Lock()
		if res, ok := s.records[key]; ok && res.Delivered {
			s.mu.Unlock()
			return res, true, nil
		}
		if f, ok := s.pending[key]; ok {
			s.mu.Unlock()
			select {
			case <-f.done:
				if f.res.Delivered {
					return f.res, true, nil
				}
				continue
			case <-ctx.Done():
				return DeliveryResult{}, false, ctx.Err()
			}
		}
		s.pending[key] = &flight{done: make(chan struct{})}
		s.mu.Unlock()
		return DeliveryResult{}, false, nil
	}
}

func (s *Service) finish(key string) {
	s.mu.Lock()
	if f, ok := s.pending[key]; ok {
		delete(s.pending, key)
		close(f.done)
	}
	s.mu.Unlock()
}

func (s *Service) store(key string, res DeliveryResult) {
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.records[key]; !exists {
		s.order = append(s.order, key)
	}
	s.records[key] = res
	if f := s.pending[key]; f != nil {
		f.res = res
	}
	for len(s.order) > s.cfg.MaxRecords {
		delete(s.records, s.order[0])
		s.order = s.order[1:]
	}
}
