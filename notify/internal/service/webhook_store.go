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
	"slices"
	"strconv"
	"strings"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

// Webhook 持久化存储相关哨兵错误。
var (
	// ErrWebhookNotFound 在指定 Webhook ID 不存在时返回。
	ErrWebhookNotFound = errors.New("webhook not found")
	// ErrWebhookKeyRequired 在未配置加密密钥却尝试保存签名密钥或请求头时返回。
	ErrWebhookKeyRequired = errors.New("webhook encryption key is not configured; cannot store a signing secret or headers")
)

// webhookCols 定义 webhooks 表查询与写入共用的列清单。
const webhookCols = `id, target, url, secret_ct, secret_nonce, headers_ct, headers_nonce, enabled, created_at, updated_at, format, telegram_chat_id, telegram_keyboard`

// WebhookInput 用于创建或更新持久化 Webhook。更新时，空的 Target/URL/Secret/Format/TelegramChatID
// 或 nil 的 Headers/TelegramKeyboard 会保留原值；ClearSecret 用于移除签名密钥；KeepEnabled 在更新时
// 保留原启用状态（新建时默认启用）；UpdateOnly 在目标不存在时返回 [ErrWebhookNotFound]。
type WebhookInput struct {
	ID, Target, URL, Format, TelegramChatID string
	Secret                                  string
	ClearSecret                             bool
	Headers                                 map[string]string
	TelegramKeyboard                        json.RawMessage
	Enabled                                 bool
	KeepEnabled, UpdateOnly                 bool
}

// WebhookInfo 表示持久化 Webhook 的脱敏视图，不包含任何密钥材料。
type WebhookInfo struct {
	ID, Target, URL, Format, TelegramChatID string
	HasSecret, Enabled                      bool
	HeaderNames                             []string
	TelegramKeyboard                        json.RawMessage
	CreatedAt, UpdatedAt                    time.Time
}

// webhookRow 表示从数据库读取出的 Webhook 完整内部行数据。
type webhookRow struct {
	info      WebhookInfo
	ct, nonce []byte
	headers   map[string]string
	keyboard  [][]map[string]any
}

// ValidateTarget 校验 target 是否为 "*"、"user:<id>" 或 "role:<name>" 并返回规范化形式。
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

// deriveHKDFKey 使用 HKDF-SHA256 从主密钥派生子用途 AES-256 密钥。
func deriveHKDFKey(master []byte, info string) ([]byte, error) {
	if len(master) == 0 {
		return nil, nil
	}
	return hkdf.Key(sha256.New, master, nil, info, 32)
}

// deriveWebhookKey 派生用于加密 Webhook 签名密钥的对称密钥。
func deriveWebhookKey(master []byte) ([]byte, error) {
	return deriveHKDFKey(master, "hbots/notify/webhook")
}

// deriveWebhookHeadersKey 派生用于加密 Webhook 自定义请求头的对称密钥。
func deriveWebhookHeadersKey(master []byte) ([]byte, error) {
	return deriveHKDFKey(master, "hbots/notify/webhook-headers")
}

// gcmWithKey 根据给定密钥构造 AES-GCM AEAD 实例。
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

// sealWithKey 使用 AES-GCM 和随机 nonce 加密数据并绑定 AAD。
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

// openWithKey 使用 AES-GCM 校验并解密密文。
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

// seal 加密指定 Webhook 的签名密钥。
func (s *Service) seal(id, secret string) (nonce, ct []byte, err error) {
	return sealWithKey(s.key, "hbots/notify/webhook:"+id, []byte(secret))
}

// sealHeaders 加密指定 Webhook 的自定义请求头 JSON。
func (s *Service) sealHeaders(id string, raw []byte) (nonce, ct []byte, err error) {
	return sealWithKey(s.headersKey, "hbots/notify/webhook-headers:"+id, raw)
}

// decodeHeaders 解密并反序列化指定 Webhook 的自定义请求头映射。
func (s *Service) decodeHeaders(id string, nonce, ct []byte) (map[string]string, error) {
	if len(ct) == 0 {
		return map[string]string{}, nil
	}
	payload, err := openWithKey(s.headersKey, "hbots/notify/webhook-headers:"+id, nonce, ct)
	if err != nil {
		return nil, err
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

// config 将数据库行解密转换为可用于投递的 [WebhookConfig]。
func (s *Service) config(r webhookRow) (WebhookConfig, error) {
	cfg := WebhookConfig{URL: r.info.URL, Headers: r.headers, Format: r.info.Format, TelegramChatID: r.info.TelegramChatID, TelegramKeyboard: r.keyboard}
	if len(r.ct) == 0 {
		return cfg, nil
	}
	plain, err := openWithKey(s.key, "hbots/notify/webhook:"+r.info.ID, r.nonce, r.ct)
	cfg.Secret = string(plain)
	return cfg, err
}

// scanWebhook 从查询结果行扫描并解密 Webhook 记录。
func (s *Service) scanWebhook(sc interface{ Scan(...any) error }) (webhookRow, error) {
	var r webhookRow
	var keyboardJSON string
	var headersCT, headersNonce []byte
	var created, updated int64
	if err := sc.Scan(&r.info.ID, &r.info.Target, &r.info.URL, &r.ct, &r.nonce, &headersCT, &headersNonce, &r.info.Enabled, &created, &updated, &r.info.Format, &r.info.TelegramChatID, &keyboardJSON); err != nil {
		return r, err
	}
	hdrs, err := s.decodeHeaders(r.info.ID, headersNonce, headersCT)
	if err != nil {
		return r, err
	}
	r.headers = hdrs
	if strings.TrimSpace(keyboardJSON) != "" {
		if r.keyboard, err = parseTelegramKeyboard(json.RawMessage(keyboardJSON)); err != nil {
			return r, err
		}
		r.info.TelegramKeyboard = json.RawMessage(keyboardJSON)
	}
	r.info.HasSecret = len(r.ct) > 0
	r.info.HeaderNames = slices.Sorted(maps.Keys(r.headers))
	r.info.CreatedAt, r.info.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return r, nil
}

// queryWebhooks 按可选 WHERE 条件查询 webhooks 表并按 ID 排序。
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

// UpsertWebhook 创建或更新由 in.ID 标识的持久化 Webhook。
func (s *Service) UpsertWebhook(ctx context.Context, in WebhookInput) (WebhookInfo, error) {
	info, _, err := s.SaveWebhook(ctx, in)
	return info, err
}

// SaveWebhook 创建或更新由 in.ID 标识的持久化 Webhook，并返回是否为新建记录。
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
	var existingTarget, existingURL, existingFormat, existingChatID, existingKeyboard string
	var existingEnabled bool
	now, created := time.Now().Unix(), time.Now().Unix()
	err = tx.QueryRowContext(ctx, `SELECT target, url, secret_ct, secret_nonce, headers_ct, headers_nonce, enabled, created_at, format, telegram_chat_id, telegram_keyboard FROM webhooks WHERE id = ?`, id).
		Scan(&existingTarget, &existingURL, &ct, &nonce, &existingHeadersCT, &existingHeadersNonce, &existingEnabled, &created, &existingFormat, &existingChatID, &existingKeyboard)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return WebhookInfo{}, false, err
	}
	existed := err == nil
	if in.UpdateOnly && !existed {
		return WebhookInfo{}, false, ErrWebhookNotFound
	}
	rawTarget, rawURL := strings.TrimSpace(in.Target), strings.TrimSpace(in.URL)
	format, chatID, keyboardJSON := strings.TrimSpace(in.Format), strings.TrimSpace(in.TelegramChatID), strings.TrimSpace(string(in.TelegramKeyboard))
	if existed {
		rawTarget, rawURL = cmp.Or(rawTarget, existingTarget), cmp.Or(rawURL, existingURL)
		format, chatID = cmp.Or(format, existingFormat), cmp.Or(chatID, existingChatID)
		if in.TelegramKeyboard == nil {
			keyboardJSON = existingKeyboard
		}
	}
	target, err := ValidateTarget(rawTarget)
	if err != nil {
		return WebhookInfo{}, false, err
	}
	storedURL, err := storeWebhookURL(rawURL)
	if err != nil {
		return WebhookInfo{}, false, err
	}
	if format, err = normalizeWebhookFormat(format); err != nil {
		return WebhookInfo{}, false, err
	}
	if format == "telegram" && chatID == "" {
		return WebhookInfo{}, false, fmt.Errorf("telegram_chat_id is required when format is telegram")
	}
	keyboard, err := parseTelegramKeyboard(json.RawMessage(keyboardJSON))
	if err != nil {
		return WebhookInfo{}, false, err
	}
	if len(keyboard) == 0 {
		keyboardJSON = ""
	} else if raw, mErr := json.Marshal(keyboard); mErr != nil {
		return WebhookInfo{}, false, mErr
	} else {
		keyboardJSON = string(raw)
	}
	hasSecret := (len(ct) > 0 && !in.ClearSecret) || in.Secret != ""
	if webhookUsesSecretPlaceholder(storedURL) && !hasSecret {
		return WebhookInfo{}, false, fmt.Errorf("url contains {secret} but no secret is configured")
	}
	if webhookUsesSecretPlaceholder(storedURL) && len(s.key) == 0 {
		return WebhookInfo{}, false, ErrWebhookKeyRequired
	}
	if !webhookUsesSecretPlaceholder(storedURL) {
		secret := in.Secret
		lostPlaceholder := existed && webhookUsesSecretPlaceholder(existingURL)
		if secret == "" && lostPlaceholder && hasSecret && len(ct) > 0 && len(s.key) > 0 {
			plain, openErr := openWithKey(s.key, "hbots/notify/webhook:"+id, nonce, ct)
			if openErr != nil {
				return WebhookInfo{}, false, openErr
			}
			secret = string(plain)
		}
		if secret != "" {
			if _, err := standardwebhooks.NewWebhook(secret); err != nil {
				return WebhookInfo{}, false, fmt.Errorf("secret: %w", err)
			}
		}
	}
	enabled := in.Enabled
	if in.KeepEnabled {
		enabled = !existed || existingEnabled
	}
	hdrs := in.Headers
	var headersCT, headersNonce []byte
	if hdrs == nil && existed {
		hdrs, err = s.decodeHeaders(id, existingHeadersNonce, existingHeadersCT)
		if err != nil {
			return WebhookInfo{}, false, err
		}
		headersCT, headersNonce = existingHeadersCT, existingHeadersNonce
	} else if len(hdrs) > 0 {
		rawHeaders, err := json.Marshal(hdrs)
		if err != nil {
			return WebhookInfo{}, false, err
		}
		if headersNonce, headersCT, err = s.sealHeaders(id, rawHeaders); err != nil {
			return WebhookInfo{}, false, err
		}
	}
	if hdrs == nil {
		hdrs = map[string]string{}
	}
	if in.ClearSecret {
		ct, nonce = nil, nil
	} else if in.Secret != "" {
		if nonce, ct, err = s.seal(id, in.Secret); err != nil {
			return WebhookInfo{}, false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO webhooks(`+webhookCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET target=excluded.target, url=excluded.url, secret_ct=excluded.secret_ct, secret_nonce=excluded.secret_nonce, headers_ct=excluded.headers_ct, headers_nonce=excluded.headers_nonce, enabled=excluded.enabled, format=excluded.format, telegram_chat_id=excluded.telegram_chat_id, telegram_keyboard=excluded.telegram_keyboard, updated_at=excluded.updated_at`,
		id, target, storedURL, ct, nonce, headersCT, headersNonce, enabled, created, now, format, chatID, keyboardJSON); err != nil {
		return WebhookInfo{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return WebhookInfo{}, false, err
	}
	info := WebhookInfo{ID: id, Target: target, URL: storedURL, Format: format, TelegramChatID: chatID, Enabled: enabled,
		CreatedAt: time.Unix(created, 0).UTC(), UpdatedAt: time.Unix(now, 0).UTC()}
	if keyboardJSON != "" {
		info.TelegramKeyboard = json.RawMessage(keyboardJSON)
	}
	return scanInfo(webhookRow{info: info, ct: ct, headers: hdrs, keyboard: keyboard}), !existed, nil
}

// scanInfo 根据内部行数据填充脱敏视图字段。
func scanInfo(r webhookRow) WebhookInfo {
	r.info.HasSecret = len(r.ct) > 0
	r.info.HeaderNames = slices.Sorted(maps.Keys(r.headers))
	return r.info
}

// ListWebhooks 按 ID 顺序返回全部持久化 Webhook 的脱敏视图。
func (s *Service) ListWebhooks(ctx context.Context) ([]WebhookInfo, error) {
	rows, err := s.queryWebhooks(ctx, ``)
	out := make([]WebhookInfo, len(rows))
	for i, r := range rows {
		out[i] = r.info
	}
	return out, err
}

// GetWebhook 返回单个脱敏 Webhook；不存在时返回 [ErrWebhookNotFound]。
func (s *Service) GetWebhook(ctx context.Context, id string) (WebhookInfo, error) {
	r, err := s.webhookRow(ctx, id)
	return r.info, err
}

// webhookRow 按 ID 读取单条持久化 Webhook 内部记录。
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

// DeleteWebhook 删除指定 ID 的 Webhook；不存在时返回 [ErrWebhookNotFound]。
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

// TestWebhook 同步向指定 Webhook 投递一条测试事件（含重试）。
func (s *Service) TestWebhook(ctx context.Context, id string) error {
	r, err := s.webhookRow(ctx, id)
	if err != nil {
		return err
	}
	cfg, err := s.config(r)
	if err != nil {
		return err
	}
	return s.post(ctx, cfg, "test-"+strconv.FormatInt(time.Now().UnixNano(), 10), Item{To: r.info.Target, Kind: "webhook.test", Payload: map[string]any{"webhook_id": r.info.ID}})
}

// messageTarget 将消息收件人规范化为 Webhook 目标格式。
func messageTarget(to string) string {
	if t, err := ValidateTarget(to); err == nil {
		return t
	}
	return "user:" + strings.TrimSpace(to)
}

// hasDynamic 报告是否存在可能匹配 to 或其展开成员的启用中持久化 Webhook；
// 查询失败时视为匹配，以便后台阶段重试并上报错误。
func (s *Service) hasDynamic(ctx context.Context, to string, stored []Item) bool {
	where, args := webhookTargetQuery(webhookMatchTargets(to, stored, true))
	rows, err := s.queryWebhooks(context.WithoutCancel(ctx), where, args...)
	return err != nil || len(rows) > 0
}

// deliverDynamic 将 item 投递至全部匹配的持久化 Webhook：角色与通配订阅者仅接收原始消息一次，
// 展开后的每个成员也会向其 user:<id> Webhook 投递。
func (s *Service) deliverDynamic(ctx context.Context, item Item) {
	targets := webhookMatchTargets(item.To, []Item{item}, item.lead)
	if len(targets) == 0 {
		return
	}
	where, args := webhookTargetQuery(targets)
	rows, err := s.queryWebhooks(ctx, where, args...)
	if err != nil {
		s.fail(WebhookFailure{To: item.To, Kind: item.Kind, Error: err.Error()})
		return
	}
	msgID := strconv.FormatInt(item.Seq, 10)
	for _, r := range rows {
		deliverItem := item
		if strings.HasPrefix(messageTarget(item.To), "role:") && (r.info.Target == "*" || strings.HasPrefix(r.info.Target, "role:")) {
			deliverItem.UserID = ""
		}
		cfg, err := s.config(r)
		if err == nil {
			err = s.post(ctx, cfg, msgID, deliverItem)
		}
		if err != nil {
			s.fail(WebhookFailure{URL: r.info.URL, To: item.To, Kind: item.Kind, Error: err.Error()})
		}
	}
}

// webhookMatchTargets 计算消息应匹配的 Webhook 目标集合。
func webhookMatchTargets(to string, stored []Item, includeOriginal bool) []string {
	seen := map[string]struct{}{}
	var targets []string
	add := func(target string) {
		if target == "" {
			return
		}
		if _, ok := seen[target]; ok {
			return
		}
		seen[target] = struct{}{}
		targets = append(targets, target)
	}
	if includeOriginal {
		add(messageTarget(to))
		add("*")
	}
	if strings.HasPrefix(messageTarget(to), "role:") {
		for _, item := range stored {
			if item.UserID != "" {
				add("user:" + item.UserID)
			}
		}
	}
	return targets
}

// webhookTargetQuery 根据目标列表生成启用状态过滤的 WHERE 子句与参数。
func webhookTargetQuery(targets []string) (string, []any) {
	if len(targets) == 0 {
		return `WHERE 0`, nil
	}
	args := make([]any, len(targets))
	for i, target := range targets {
		args[i] = target
	}
	return `WHERE enabled = 1 AND target IN (` + strings.TrimSuffix(strings.Repeat("?,", len(targets)), ",") + `)`, args
}

// fail 调用可选的 Webhook 失败回调。
func (s *Service) fail(f WebhookFailure) {
	if s.onFail != nil {
		s.onFail(f)
	}
}
