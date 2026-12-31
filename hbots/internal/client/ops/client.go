// Package ops implements the remote HTTP client for HBots /v1/ops/* control endpoints.
package ops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/secret"
)

const (
	DefaultTimeout = 30 * time.Second
	sealAlgorithm  = "x25519-hkdf-sha256-aes-256-gcm"
	maxRespBytes   = 4 << 20
)

type Status struct {
	Status        string    `json:"status"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	Addr          string    `json:"addr"`
	OpsAddr       string    `json:"ops_addr,omitempty"`
	SealPublicKey string    `json:"seal_public_key,omitempty"`
}

type User struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Status string   `json:"status"`
	Roles  []string `json:"roles"`
}

type TokenInfo struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

type IssuedToken struct {
	TokenInfo
	Token string `json:"token"`
}

type OAuthGrant struct {
	Code      string    `json:"code"`
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	ExpiresAt time.Time `json:"expires_at"`
}

type OAuthSession struct {
	FamilyID  string    `json:"family_id"`
	ClientID  string    `json:"client_id"`
	UserID    string    `json:"user_id"`
	Resource  string    `json:"resource"`
	Scope     string    `json:"scope"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type PairResult struct {
	User             User      `json:"user"`
	Token            string    `json:"token"`
	TokenID          string    `json:"token_id"`
	CreatedAt        time.Time `json:"created_at"`
	RevokedOldTokens int       `json:"revoked_old_tokens,omitempty"`
}

type Pipeline struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Mode     string `json:"mode"`
	FileName string `json:"file_name,omitempty"`
	Content  string `json:"content,omitempty"`
}

type Webhook struct {
	ID               string          `json:"id"`
	Target           string          `json:"target"`
	URL              string          `json:"url"`
	HasSecret        bool            `json:"has_secret"`
	Enabled          bool            `json:"enabled"`
	HeaderNames      []string        `json:"header_names,omitempty"`
	Format           string          `json:"format,omitempty"`
	TelegramChatID   string          `json:"telegram_chat_id,omitempty"`
	TelegramKeyboard json.RawMessage `json:"telegram_keyboard,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

type WebhookUpsert struct {
	ID               string            `json:"id,omitempty"`
	Target           string            `json:"target,omitempty"`
	URL              string            `json:"url,omitempty"`
	Secret           string            `json:"secret,omitempty"`
	ClearSecret      bool              `json:"clear_secret,omitempty"`
	Headers          map[string]string `json:"headers"`
	Format           string            `json:"format,omitempty"`
	TelegramChatID   string            `json:"telegram_chat_id,omitempty"`
	TelegramKeyboard json.RawMessage   `json:"telegram_keyboard,omitempty"`
	Enabled          *bool             `json:"enabled,omitempty"`
}

type Client struct {
	baseURL, token string
	http           *http.Client
}

func New(baseURL, token string, timeout time.Duration) (*Client, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("无效的服务端 Ops 地址 %q：必须为合法的 http:// 或 https:// 地址", baseURL)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{baseURL: baseURL, token: strings.TrimSpace(token), http: &http.Client{Timeout: timeout}}, nil
}

func doJSON[T any](c *Client, ctx context.Context, method, path string, auth bool, body any) (T, error) {
	var out T
	return out, c.do(ctx, method, path, auth, body, &out)
}

func (c *Client) Pair(ctx context.Context, code, name string) (PairResult, error) {
	return doJSON[PairResult](c, ctx, http.MethodPost, "/v1/ops/pair", false, map[string]string{"code": strings.TrimSpace(code), "name": strings.TrimSpace(name)})
}
func (c *Client) Status(ctx context.Context) (Status, error) {
	return doJSON[Status](c, ctx, http.MethodGet, "/v1/ops/status", true, nil)
}
func (c *Client) ListUsers(ctx context.Context) ([]User, error) {
	r, err := doJSON[struct {
		Users []User `json:"users"`
	}](c, ctx, http.MethodGet, "/v1/ops/users", true, nil)
	return r.Users, err
}
func (c *Client) CreateUser(ctx context.Context, name string, roles []string) (User, error) {
	return doJSON[User](c, ctx, http.MethodPost, "/v1/ops/users", true, map[string]any{"name": strings.TrimSpace(name), "roles": roles})
}
func (c *Client) SetUserRoles(ctx context.Context, id string, roles []string) (User, error) {
	return doJSON[User](c, ctx, http.MethodPut, "/v1/ops/users/"+url.PathEscape(id)+"/roles", true, map[string]any{"roles": roles})
}
func (c *Client) FreezeUser(ctx context.Context, id string) (User, error) {
	return doJSON[User](c, ctx, http.MethodPost, "/v1/ops/users/"+url.PathEscape(id)+"/freeze", true, nil)
}
func (c *Client) UnfreezeUser(ctx context.Context, id string) (User, error) {
	return doJSON[User](c, ctx, http.MethodPost, "/v1/ops/users/"+url.PathEscape(id)+"/unfreeze", true, nil)
}
func (c *Client) IssueToken(ctx context.Context, userID string) (IssuedToken, error) {
	return doJSON[IssuedToken](c, ctx, http.MethodPost, "/v1/ops/users/"+url.PathEscape(userID)+"/tokens", true, nil)
}
func (c *Client) ListTokens(ctx context.Context, userID string) ([]TokenInfo, error) {
	r, err := doJSON[struct {
		Tokens []TokenInfo `json:"tokens"`
	}](c, ctx, http.MethodGet, "/v1/ops/users/"+url.PathEscape(userID)+"/tokens", true, nil)
	return r.Tokens, err
}
func (c *Client) RevokeToken(ctx context.Context, userID, tokenID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/users/"+url.PathEscape(userID)+"/tokens/"+url.PathEscape(tokenID), true, nil, nil)
}
func (c *Client) IssueOAuthGrant(ctx context.Context, user string) (OAuthGrant, error) {
	return doJSON[OAuthGrant](c, ctx, http.MethodPost, "/v1/ops/oauth/grants", true, map[string]string{"user": strings.TrimSpace(user)})
}
func (c *Client) ListOAuthSessions(ctx context.Context, userID string) ([]OAuthSession, error) {
	r, err := doJSON[struct {
		Sessions []OAuthSession `json:"sessions"`
	}](c, ctx, http.MethodGet, "/v1/ops/users/"+url.PathEscape(userID)+"/oauth/sessions", true, nil)
	return r.Sessions, err
}
func (c *Client) RevokeOAuthSession(ctx context.Context, userID, familyID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/users/"+url.PathEscape(userID)+"/oauth/sessions/"+url.PathEscape(familyID), true, nil, nil)
}
func (c *Client) ListSecrets(ctx context.Context) ([]string, error) {
	r, err := doJSON[struct {
		Secrets []string `json:"secrets"`
	}](c, ctx, http.MethodGet, "/v1/ops/secrets", true, nil)
	return r.Secrets, err
}
func (c *Client) DeleteSecret(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/secrets/"+url.PathEscape(strings.TrimSpace(name)), true, nil, nil)
}

func (c *Client) SetSecret(ctx context.Context, name, plaintext string) error {
	name = strings.TrimSpace(name)
	if name == "" || plaintext == "" {
		return fmt.Errorf("密钥名和密钥值均不能为空")
	}
	pk, err := doJSON[struct {
		Algorithm string `json:"algorithm"`
		PublicKey string `json:"public_key"`
	}](c, ctx, http.MethodGet, "/v1/ops/secrets/public-key", true, nil)
	if err != nil {
		return err
	}
	if pk.Algorithm != "" && pk.Algorithm != sealAlgorithm {
		return fmt.Errorf("不支持的服务端密钥封装算法：%s", pk.Algorithm)
	}
	pubKey, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pk.PublicKey))
	if err != nil || len(pubKey) != 32 {
		return fmt.Errorf("服务端返回的密钥封装公钥格式无效")
	}
	sealed, err := secret.Seal(pubKey, plaintext)
	if err != nil {
		return fmt.Errorf("客户端加密密封密钥失败")
	}
	return c.do(ctx, http.MethodPut, "/v1/ops/secrets/"+url.PathEscape(name), true, map[string]string{"sealed": base64.StdEncoding.EncodeToString(sealed)}, nil)
}

func (c *Client) ListPipelines(ctx context.Context) ([]Pipeline, error) {
	r, err := doJSON[struct {
		Pipelines []Pipeline `json:"pipelines"`
	}](c, ctx, http.MethodGet, "/v1/ops/pipelines", true, nil)
	return r.Pipelines, err
}
func (c *Client) CheckPipeline(ctx context.Context, name, fileName, content string) (Pipeline, error) {
	r, err := doJSON[struct {
		Pipeline Pipeline `json:"pipeline"`
	}](c, ctx, http.MethodPost, "/v1/ops/pipelines/check", true, map[string]string{"name": strings.TrimSpace(name), "file_name": strings.TrimSpace(fileName), "content": content})
	return r.Pipeline, err
}
func (c *Client) GetPipeline(ctx context.Context, name string) (Pipeline, error) {
	return doJSON[Pipeline](c, ctx, http.MethodGet, "/v1/ops/pipelines/"+url.PathEscape(strings.TrimSpace(name)), true, nil)
}
func (c *Client) PushPipeline(ctx context.Context, name, content string) (Pipeline, error) {
	return doJSON[Pipeline](c, ctx, http.MethodPut, "/v1/ops/pipelines/"+url.PathEscape(strings.TrimSpace(name)), true, map[string]string{"content": content})
}
func (c *Client) DeletePipeline(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/pipelines/"+url.PathEscape(strings.TrimSpace(name)), true, nil, nil)
}

func (c *Client) ListWebhooks(ctx context.Context) ([]Webhook, error) {
	r, err := doJSON[struct {
		Webhooks []Webhook `json:"webhooks"`
	}](c, ctx, http.MethodGet, "/v1/ops/webhooks", true, nil)
	return r.Webhooks, err
}
func (c *Client) UpsertWebhook(ctx context.Context, req WebhookUpsert) (Webhook, error) {
	return doJSON[Webhook](c, ctx, http.MethodPost, "/v1/ops/webhooks", true, req)
}
func (c *Client) DeleteWebhook(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/webhooks/"+url.PathEscape(strings.TrimSpace(id)), true, nil, nil)
}
func (c *Client) TestWebhook(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/ops/webhooks/"+url.PathEscape(strings.TrimSpace(id))+"/test", true, nil, nil)
}

func (c *Client) do(ctx context.Context, method, path string, auth bool, body, out any) error {
	if auth && c.token == "" {
		return fmt.Errorf("缺少管理员 Token：请先运行 hbots ops pair，或通过 --ops-token / HBOTS_OPS_TOKEN 指定")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("序列化请求失败：%w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("构造请求失败：%w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		msg := err.Error()
		if c.token != "" {
			msg = strings.ReplaceAll(msg, c.token, "<redacted>")
		}
		return fmt.Errorf("无法连接服务端 Ops 接口（%s）：%s", c.baseURL, msg)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return fmt.Errorf("读取服务端响应失败：%w", err)
	}
	if resp.StatusCode >= 400 {
		return formatAPIError(path, resp.StatusCode, raw)
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("解析服务端响应失败：返回内容不是合法 JSON")
	}
	return nil
}

func formatAPIError(path string, status int, raw []byte) error {
	var e struct {
		Error          string `json:"error"`
		Reason         string `json:"reason"`
		File           string `json:"file"`
		Line           int    `json:"line"`
		Column         int    `json:"column"`
		RollbackStatus string `json:"rollback_status"`
	}
	_ = json.Unmarshal(raw, &e)
	detail := strings.TrimSpace(e.Error)
	if detail == "" {
		detail = strings.TrimSpace(string(raw))
	}
	if e.Line > 0 && e.Reason != "" {
		return fmt.Errorf("流水线校验失败（%s:%d:%d）：%s", e.File, e.Line, e.Column, e.Reason)
	}
	if e.RollbackStatus != "" {
		return fmt.Errorf("流水线重载失败（回滚状态：%s）：%s", e.RollbackStatus, detail)
	}
	switch status {
	case http.StatusUnauthorized:
		if path == "/v1/ops/pair" {
			return fmt.Errorf("配对失败：配对码无效或已过期")
		}
		return fmt.Errorf("认证失败（HTTP 401）：管理员 Token 无效或已失效，请重新配对或检查 --ops-token")
	case http.StatusForbidden:
		if detail == "" || detail == "forbidden" || detail == "forbidden: admin role required" {
			return fmt.Errorf("权限不足（HTTP 403）：当前凭据缺少 admin 管理员权限")
		}
		return fmt.Errorf("操作被拒绝（HTTP 403）：%s", detail)
	case http.StatusNotFound:
		return fmt.Errorf("目标资源不存在（HTTP 404）：%s", detail)
	case http.StatusConflict:
		return fmt.Errorf("操作冲突（HTTP 409）：%s", detail)
	case http.StatusBadRequest:
		return fmt.Errorf("请求参数错误（HTTP 400）：%s", detail)
	default:
		return fmt.Errorf("服务端请求失败（HTTP %d）：%s", status, detail)
	}
}
