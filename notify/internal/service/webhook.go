package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v5"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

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
			if item.lead {
				deliverItem := item
				if strings.HasPrefix(messageTarget(item.To), "role:") {
					deliverItem.UserID = ""
				}
				body, _ := json.Marshal(deliverItem)
				for _, hook := range s.hooks {
					if err := s.post(ctx, hook, strconv.FormatInt(item.Seq, 10), item); err != nil {
						s.fail(WebhookFailure{URL: hook.URL, To: item.To, Kind: item.Kind, Error: err.Error()})
					}
				}
			}
			if ctx.Err() == nil {
				s.deliverDynamic(ctx, item)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.wake:
		}
	}
}

func (s *Service) post(ctx context.Context, hook WebhookConfig, msgID string, item Item) error {
	bo := backoff.NewExponentialBackOff()
	bo.InitialInterval = s.retryInitial
	_, err := backoff.Retry(ctx, func() (struct{}, error) {
		err := s.deliver(ctx, hook, msgID, item)
		if err == nil {
			return struct{}{}, nil
		}
		if !retryable(err) {
			return struct{}{}, backoff.Permanent(err)
		}
		return struct{}{}, err
	}, backoff.WithBackOff(bo), backoff.WithMaxTries(s.maxRetries+1), backoff.WithMaxElapsedTime(0))
	return redactWebhookError(err, hook)
}

func (s *Service) deliver(ctx context.Context, hook WebhookConfig, msgID string, item Item) (err error) {
	defer func() { err = redactWebhookError(err, hook) }()
	body, err := webhookBody(hook, item)
	if err != nil {
		return err
	}
	target, err := resolveWebhookURL(hook)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	for key, value := range hook.Headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", "application/json")
	if hook.Secret != "" && !webhookUsesSecretPlaceholder(hook.URL) {
		wh, err := standardwebhooks.NewWebhook(hook.Secret)
		if err != nil {
			return err
		}
		now := time.Now()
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
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return statusError(resp.StatusCode)
	}
	if hook.Format == "telegram" {
		return checkTelegramOK(resp.Body)
	}
	return nil
}

func checkTelegramOK(r io.Reader) error {
	var body struct {
		OK bool `json:"ok"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&body); err != nil {
		return fmt.Errorf("telegram response is invalid: %w", err)
	}
	if !body.OK {
		return fmt.Errorf("telegram send failed")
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
