package service

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

var (
	// ErrWebhookNotFound is returned when a webhook id does not exist.
	ErrWebhookNotFound = errors.New("webhook not found")
	// ErrWebhookKeyRequired is returned when a signing secret or headers are saved without an encryption key.
	ErrWebhookKeyRequired = errors.New("webhook encryption key is not configured; cannot store a signing secret or headers")
)

const webhookCols = `id, target, url, secret_ct, secret_nonce, headers_json, headers_ct, headers_nonce, enabled, created_at, updated_at`

// WebhookInput creates or updates a persistent webhook. On update, empty
// Target/URL/Secret or nil Headers keep stored values; ClearSecret removes the
// secret and a non-nil empty Headers clears headers. KeepEnabled preserves the
// stored Enabled state on update and defaults to true on create. UpdateOnly
// returns ErrWebhookNotFound when the webhook does not exist.
type WebhookInput struct {
	ID, Target, URL         string
	Secret                  string
	ClearSecret             bool
	Headers                 map[string]string
	Enabled                 bool
	KeepEnabled, UpdateOnly bool
}

// WebhookInfo is the redacted view of a webhook; it never carries secret material.
type WebhookInfo struct {
	ID, Target, URL      string
	HasSecret, Enabled   bool
	HeaderNames          []string
	CreatedAt, UpdatedAt time.Time
}

type webhookRow struct {
	info      WebhookInfo
	ct, nonce []byte
	headers   map[string]string
}

// ValidateTarget checks that target is "*", "user:<id>" or "role:<name>" and returns its normalized form.
func ValidateTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "*" {
		return target, nil
	}
	for _, p := range []string{"user:", "role:"} {
		if v, ok := strings.CutPrefix(target, p); ok {
			if v = strings.TrimSpace(v); v != "" {
				return p + v, nil
			}
		}
	}
	return "", fmt.Errorf("target must be user:<id>, role:<name> or *")
}

func deriveHKDFKey(master []byte, info string) ([]byte, error) {
	if len(master) == 0 {
		return nil, nil
	}
	return hkdf.Key(sha256.New, master, nil, info, 32)
}

func deriveWebhookKey(master []byte) ([]byte, error) {
	return deriveHKDFKey(master, "hbots/notify/webhook")
}

func deriveWebhookHeadersKey(master []byte) ([]byte, error) {
	return deriveHKDFKey(master, "hbots/notify/webhook-headers")
}

func gcmWithKey(key []byte) (cipher.AEAD, error) {
	if len(key) == 0 {
		return nil, ErrWebhookKeyRequired
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealWithKey(key []byte, aad string, plain []byte) (nonce, ct []byte, err error) {
	g, err := gcmWithKey(key)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, g.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, g.Seal(nil, nonce, plain, []byte(aad)), nil
}

func openWithKey(key []byte, aad string, nonce, ct []byte) ([]byte, error) {
	g, err := gcmWithKey(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != g.NonceSize() {
		return nil, fmt.Errorf("invalid nonce size")
	}
	return g.Open(nil, nonce, ct, []byte(aad))
}

func (s *Service) seal(id, secret string) (nonce, ct []byte, err error) {
	return sealWithKey(s.key, "hbots/notify/webhook:"+id, []byte(secret))
}

func (s *Service) sealHeaders(id string, raw []byte) (nonce, ct []byte, err error) {
	return sealWithKey(s.headersKey, "hbots/notify/webhook-headers:"+id, raw)
}

func (s *Service) decodeHeaders(id, rawJSON string, nonce, ct []byte) (map[string]string, error) {
	var payload []byte
	if len(ct) > 0 {
		var err error
		if payload, err = openWithKey(s.headersKey, "hbots/notify/webhook-headers:"+id, nonce, ct); err != nil {
			return nil, err
		}
	} else if strings.TrimSpace(rawJSON) == "" {
		return map[string]string{}, nil
	} else {
		payload = []byte(rawJSON)
	}
	var hdrs map[string]string
	if err := json.Unmarshal(payload, &hdrs); err != nil {
		return nil, err
	}
	if hdrs == nil {
		hdrs = map[string]string{}
	}
	return hdrs, nil
}

func (s *Service) config(r webhookRow) (WebhookConfig, error) {
	cfg := WebhookConfig{URL: r.info.URL, Headers: r.headers}
	if len(r.ct) == 0 {
		return cfg, nil
	}
	plain, err := openWithKey(s.key, "hbots/notify/webhook:"+r.info.ID, r.nonce, r.ct)
	cfg.Secret = string(plain)
	return cfg, err
}

func (s *Service) scanWebhook(sc interface{ Scan(...any) error }) (webhookRow, error) {
	var r webhookRow
	var raw string
	var headersCT, headersNonce []byte
	var created, updated int64
	if err := sc.Scan(&r.info.ID, &r.info.Target, &r.info.URL, &r.ct, &r.nonce, &raw, &headersCT, &headersNonce, &r.info.Enabled, &created, &updated); err != nil {
		return r, err
	}
	hdrs, err := s.decodeHeaders(r.info.ID, raw, headersNonce, headersCT)
	if err != nil {
		return r, err
	}
	r.headers = hdrs
	r.info.HasSecret = len(r.ct) > 0
	r.info.HeaderNames = slices.Sorted(maps.Keys(r.headers))
	r.info.CreatedAt, r.info.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return r, nil
}

func (s *Service) queryWebhooks(ctx context.Context, where string, args ...any) ([]webhookRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("notify closed")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+webhookCols+` FROM webhooks `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []webhookRow
	for rows.Next() {
		r, err := s.scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertWebhook creates or updates the webhook identified by in.ID.
func (s *Service) UpsertWebhook(ctx context.Context, in WebhookInput) (WebhookInfo, error) {
	info, _, err := s.SaveWebhook(ctx, in)
	return info, err
}

// SaveWebhook creates or updates the webhook identified by in.ID, reporting whether it was newly created.
func (s *Service) SaveWebhook(ctx context.Context, in WebhookInput) (WebhookInfo, bool, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return WebhookInfo{}, false, fmt.Errorf("webhook id is required")
	}
	if in.Secret != "" {
		if in.ClearSecret {
			return WebhookInfo{}, false, fmt.Errorf("secret and clear_secret are mutually exclusive")
		}
		if len(s.key) == 0 {
			return WebhookInfo{}, false, ErrWebhookKeyRequired
		}
		if _, err := standardwebhooks.NewWebhook(in.Secret); err != nil {
			return WebhookInfo{}, false, fmt.Errorf("secret: %w", err)
		}
	}
	if len(in.Headers) > 0 && len(s.headersKey) == 0 {
		return WebhookInfo{}, false, ErrWebhookKeyRequired
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return WebhookInfo{}, false, fmt.Errorf("notify closed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WebhookInfo{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var ct, nonce, existingHeadersCT, existingHeadersNonce []byte
	var existingTarget, existingURL, existingHeaders string
	var existingEnabled bool
	now, created := time.Now().Unix(), time.Now().Unix()
	err = tx.QueryRowContext(ctx, `SELECT target, url, secret_ct, secret_nonce, headers_json, headers_ct, headers_nonce, enabled, created_at FROM webhooks WHERE id = ?`, id).
		Scan(&existingTarget, &existingURL, &ct, &nonce, &existingHeaders, &existingHeadersCT, &existingHeadersNonce, &existingEnabled, &created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return WebhookInfo{}, false, err
	}
	existed := err == nil
	if in.UpdateOnly && !existed {
		return WebhookInfo{}, false, ErrWebhookNotFound
	}
	rawTarget, rawURL := strings.TrimSpace(in.Target), strings.TrimSpace(in.URL)
	if existed {
		rawTarget, rawURL = cmp.Or(rawTarget, existingTarget), cmp.Or(rawURL, existingURL)
	}
	target, err := ValidateTarget(rawTarget)
	if err != nil {
		return WebhookInfo{}, false, err
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return WebhookInfo{}, false, fmt.Errorf("url must be a valid http:// or https:// URL with a host")
	}
	enabled := in.Enabled
	if in.KeepEnabled {
		enabled = !existed || existingEnabled
	}
	hdrs := in.Headers
	headersJSON := "{}"
	var headersCT, headersNonce []byte
	preservePlaintextHeaders := false
	if hdrs == nil && existed {
		hdrs, err = s.decodeHeaders(id, existingHeaders, existingHeadersNonce, existingHeadersCT)
		if err != nil {
			return WebhookInfo{}, false, err
		}
		if len(s.headersKey) == 0 {
			headersJSON, headersCT, headersNonce = existingHeaders, existingHeadersCT, existingHeadersNonce
			preservePlaintextHeaders = true
		}
	}
	if hdrs == nil {
		hdrs = map[string]string{}
	}
	if len(hdrs) > 0 && !preservePlaintextHeaders {
		rawHeaders, err := json.Marshal(hdrs)
		if err != nil {
			return WebhookInfo{}, false, err
		}
		if headersNonce, headersCT, err = s.sealHeaders(id, rawHeaders); err != nil {
			return WebhookInfo{}, false, err
		}
	}
	if in.ClearSecret {
		ct, nonce = nil, nil
	} else if in.Secret != "" {
		if nonce, ct, err = s.seal(id, in.Secret); err != nil {
			return WebhookInfo{}, false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO webhooks(`+webhookCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET target=excluded.target, url=excluded.url, secret_ct=excluded.secret_ct, secret_nonce=excluded.secret_nonce, headers_json=excluded.headers_json, headers_ct=excluded.headers_ct, headers_nonce=excluded.headers_nonce, enabled=excluded.enabled, updated_at=excluded.updated_at`,
		id, target, u.String(), ct, nonce, headersJSON, headersCT, headersNonce, enabled, created, now); err != nil {
		return WebhookInfo{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return WebhookInfo{}, false, err
	}
	return scanInfo(webhookRow{info: WebhookInfo{ID: id, Target: target, URL: u.String(), Enabled: enabled,
		CreatedAt: time.Unix(created, 0).UTC(), UpdatedAt: time.Unix(now, 0).UTC()}, ct: ct, headers: hdrs}), !existed, nil
}

func scanInfo(r webhookRow) WebhookInfo {
	r.info.HasSecret = len(r.ct) > 0
	r.info.HeaderNames = slices.Sorted(maps.Keys(r.headers))
	return r.info
}

// ListWebhooks returns all persistent webhooks (redacted), ordered by id.
func (s *Service) ListWebhooks(ctx context.Context) ([]WebhookInfo, error) {
	rows, err := s.queryWebhooks(ctx, ``)
	out := make([]WebhookInfo, len(rows))
	for i, r := range rows {
		out[i] = r.info
	}
	return out, err
}

// GetWebhook returns one redacted webhook or ErrWebhookNotFound.
func (s *Service) GetWebhook(ctx context.Context, id string) (WebhookInfo, error) {
	r, err := s.webhookRow(ctx, id)
	return r.info, err
}

func (s *Service) webhookRow(ctx context.Context, id string) (webhookRow, error) {
	rows, err := s.queryWebhooks(ctx, `WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return webhookRow{}, err
	}
	if len(rows) == 0 {
		return webhookRow{}, ErrWebhookNotFound
	}
	return rows[0], nil
}

// DeleteWebhook removes a webhook; it returns ErrWebhookNotFound if absent.
func (s *Service) DeleteWebhook(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("notify closed")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrWebhookNotFound
	}
	return nil
}

// TestWebhook synchronously delivers a test event (with retries) to the webhook.
func (s *Service) TestWebhook(ctx context.Context, id string) error {
	r, err := s.webhookRow(ctx, id)
	if err != nil {
		return err
	}
	cfg, err := s.config(r)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(Item{To: r.info.Target, Kind: "webhook.test", Payload: map[string]any{"webhook_id": r.info.ID}})
	return s.post(ctx, cfg, "test-"+strconv.FormatInt(time.Now().UnixNano(), 10), body)
}

// messageTarget maps a message recipient to the canonical webhook target form.
func messageTarget(to string) string {
	if t, err := ValidateTarget(to); err == nil {
		return t
	}
	return "user:" + strings.TrimSpace(to)
}

// hasDynamic reports whether an enabled persistent webhook may match to. A
// failed lookup counts as a match so the background stage retries and reports it.
func (s *Service) hasDynamic(ctx context.Context, to string) bool {
	rows, err := s.queryWebhooks(context.WithoutCancel(ctx), `WHERE enabled = 1 AND target IN (?, '*')`, messageTarget(to))
	return err != nil || len(rows) > 0
}

// deliverDynamic posts item once to every enabled webhook whose target equals item.To or "*".
func (s *Service) deliverDynamic(ctx context.Context, item Item) {
	rows, err := s.queryWebhooks(ctx, `WHERE enabled = 1 AND target IN (?, '*')`, messageTarget(item.To))
	if err != nil {
		s.fail(WebhookFailure{To: item.To, Kind: item.Kind, Error: err.Error()})
		return
	}
	if strings.HasPrefix(messageTarget(item.To), "role:") {
		item.UserID = ""
	}
	body, _ := json.Marshal(item)
	msgID := strconv.FormatInt(item.Seq, 10)
	for _, r := range rows {
		cfg, err := s.config(r)
		if err == nil {
			err = s.post(ctx, cfg, msgID, body)
		}
		if err != nil {
			s.fail(WebhookFailure{URL: r.info.URL, To: item.To, Kind: item.Kind, Error: err.Error()})
		}
	}
}

func (s *Service) fail(f WebhookFailure) {
	if s.onFail != nil {
		s.onFail(f)
	}
}
