package client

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

	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/secret"
)

// Ops HTTP 客户端默认超时时间与最大响应体字节数。
const (
	// DefaultTimeout 是未指定超时时间时 Ops HTTP 客户端使用的默认请求超时。
	DefaultTimeout = 30 * time.Second
	maxRespBytes   = 4 << 20
)

// Client 是面向 HBots 服务端 /v1/ops/* 接口的管理员 HTTP 客户端。
type Client struct {
	baseURL, token string
	http           *http.Client
}

// New 构造一个连接到 baseURL 并携带管理员 Bearer 令牌的 [*Client]。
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

// doJSON 发送 HTTP JSON 请求并将响应体解码到类型参数 T。
func doJSON[T any](c *Client, ctx context.Context, method, path string, auth bool, body any) (T, error) {
	var out T
	return out, c.do(ctx, method, path, auth, body, &out)
}

// Pair 提交一次性配对码兑换管理员令牌。
func (c *Client) Pair(ctx context.Context, code, name string) (commonopsapi.PairRedeemResponse, error) {
	return doJSON[commonopsapi.PairRedeemResponse](c, ctx, http.MethodPost, "/v1/ops/pair", false, commonopsapi.PairRedeemRequest{
		Code: strings.TrimSpace(code),
		Name: strings.TrimSpace(name),
	})
}

// Status 查询远端服务端运行状态。
func (c *Client) Status(ctx context.Context) (commonopsapi.StatusResponse, error) {
	return doJSON[commonopsapi.StatusResponse](c, ctx, http.MethodGet, "/v1/ops/status", true, nil)
}

// ListUsers 列出全部用户。
func (c *Client) ListUsers(ctx context.Context) ([]commonopsapi.User, error) {
	r, err := doJSON[commonopsapi.UserListResponse](c, ctx, http.MethodGet, "/v1/ops/users", true, nil)
	return r.Users, err
}

// CreateUser 创建新用户。
func (c *Client) CreateUser(ctx context.Context, name string, roles []string) (commonopsapi.User, error) {
	return doJSON[commonopsapi.User](c, ctx, http.MethodPost, "/v1/ops/users", true, commonopsapi.CreateUserRequest{
		Name:  strings.TrimSpace(name),
		Roles: roles,
	})
}

// SetUserRoles 覆盖设置指定用户的角色列表。
func (c *Client) SetUserRoles(ctx context.Context, id string, roles []string) (commonopsapi.User, error) {
	return doJSON[commonopsapi.User](c, ctx, http.MethodPut, "/v1/ops/users/"+url.PathEscape(id)+"/roles", true, commonopsapi.SetUserRolesRequest{
		Roles: roles,
	})
}

// FreezeUser 冻结指定用户。
func (c *Client) FreezeUser(ctx context.Context, id string) (commonopsapi.User, error) {
	return doJSON[commonopsapi.User](c, ctx, http.MethodPost, "/v1/ops/users/"+url.PathEscape(id)+"/freeze", true, nil)
}

// UnfreezeUser 解冻指定用户。
func (c *Client) UnfreezeUser(ctx context.Context, id string) (commonopsapi.User, error) {
	return doJSON[commonopsapi.User](c, ctx, http.MethodPost, "/v1/ops/users/"+url.PathEscape(id)+"/unfreeze", true, nil)
}

// IssueToken 为指定用户签发新的访问令牌。
func (c *Client) IssueToken(ctx context.Context, userID string) (commonopsapi.IssuedTokenResponse, error) {
	return doJSON[commonopsapi.IssuedTokenResponse](c, ctx, http.MethodPost, "/v1/ops/users/"+url.PathEscape(userID)+"/tokens", true, nil)
}

// ListTokens 列出指定用户的令牌元信息（不含明文）。
func (c *Client) ListTokens(ctx context.Context, userID string) ([]commonopsapi.TokenInfo, error) {
	r, err := doJSON[commonopsapi.TokenListResponse](c, ctx, http.MethodGet, "/v1/ops/users/"+url.PathEscape(userID)+"/tokens", true, nil)
	return r.Tokens, err
}

// RevokeToken 吊销指定用户的特定令牌。
func (c *Client) RevokeToken(ctx context.Context, userID, tokenID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/users/"+url.PathEscape(userID)+"/tokens/"+url.PathEscape(tokenID), true, nil, nil)
}

// IssueOAuthGrant 为指定用户签发一次性 OAuth 授权码。
func (c *Client) IssueOAuthGrant(ctx context.Context, user string) (commonopsapi.OAuthGrant, error) {
	return doJSON[commonopsapi.OAuthGrant](c, ctx, http.MethodPost, "/v1/ops/oauth/grants", true, commonopsapi.IssueOAuthGrantRequest{
		User: strings.TrimSpace(user),
	})
}

// ListOAuthSessions 列出指定用户的活跃 OAuth 会话。
func (c *Client) ListOAuthSessions(ctx context.Context, userID string) ([]commonopsapi.OAuthSession, error) {
	r, err := doJSON[commonopsapi.OAuthSessionListResponse](c, ctx, http.MethodGet, "/v1/ops/users/"+url.PathEscape(userID)+"/oauth/sessions", true, nil)
	return r.Sessions, err
}

// RevokeOAuthSession 吊销指定用户的 OAuth 会话。
func (c *Client) RevokeOAuthSession(ctx context.Context, userID, familyID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/users/"+url.PathEscape(userID)+"/oauth/sessions/"+url.PathEscape(familyID), true, nil, nil)
}

// ListSecrets 列出服务端已存储的密钥名。
func (c *Client) ListSecrets(ctx context.Context) ([]string, error) {
	r, err := doJSON[commonopsapi.SecretListResponse](c, ctx, http.MethodGet, "/v1/ops/secrets", true, nil)
	return r.Secrets, err
}

// DeleteSecret 删除指定名称的密钥。
func (c *Client) DeleteSecret(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/secrets/"+url.PathEscape(strings.TrimSpace(name)), true, nil, nil)
}

// SetSecret 获取服务端公钥并在客户端密封加密后上传密钥值。
func (c *Client) SetSecret(ctx context.Context, name, plaintext string) error {
	name = strings.TrimSpace(name)
	if name == "" || plaintext == "" {
		return fmt.Errorf("密钥名和密钥值均不能为空")
	}
	pk, err := doJSON[commonopsapi.SecretPublicKeyResponse](c, ctx, http.MethodGet, "/v1/ops/secrets/public-key", true, nil)
	if err != nil {
		return err
	}
	if pk.Algorithm != "" && pk.Algorithm != commonopsapi.SealAlgorithm {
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
	return c.do(ctx, http.MethodPut, "/v1/ops/secrets/"+url.PathEscape(name), true, commonopsapi.SetSecretRequest{
		Sealed: base64.StdEncoding.EncodeToString(sealed),
	}, nil)
}

// ListPipelines 列出远端已加载流水线。
func (c *Client) ListPipelines(ctx context.Context) ([]commonopsapi.Pipeline, error) {
	r, err := doJSON[commonopsapi.PipelineListResponse](c, ctx, http.MethodGet, "/v1/ops/pipelines", true, nil)
	return r.Pipelines, err
}

// CheckPipeline 请求远端校验流水线脚本（不落盘、不热加载）。
func (c *Client) CheckPipeline(ctx context.Context, name, fileName, content string) (commonopsapi.Pipeline, error) {
	r, err := doJSON[commonopsapi.CheckPipelineResponse](c, ctx, http.MethodPost, "/v1/ops/pipelines/check", true, commonopsapi.CheckPipelineRequest{
		Name:     strings.TrimSpace(name),
		FileName: strings.TrimSpace(fileName),
		Content:  content,
	})
	return r.Pipeline, err
}

// GetPipeline 获取远端流水线元信息与脚本内容。
func (c *Client) GetPipeline(ctx context.Context, name string) (commonopsapi.Pipeline, error) {
	return doJSON[commonopsapi.Pipeline](c, ctx, http.MethodGet, "/v1/ops/pipelines/"+url.PathEscape(strings.TrimSpace(name)), true, nil)
}

// PushPipeline 推送并热加载指定名称的流水线脚本。
func (c *Client) PushPipeline(ctx context.Context, name, content string) (commonopsapi.Pipeline, error) {
	return doJSON[commonopsapi.Pipeline](c, ctx, http.MethodPut, "/v1/ops/pipelines/"+url.PathEscape(strings.TrimSpace(name)), true, commonopsapi.PushPipelineRequest{
		Content: content,
	})
}

// DeletePipeline 删除远端流水线并热卸载。
func (c *Client) DeletePipeline(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/pipelines/"+url.PathEscape(strings.TrimSpace(name)), true, nil, nil)
}

// ListWebhooks 列出所有脱敏后的出站通知 Webhook。
func (c *Client) ListWebhooks(ctx context.Context) ([]commonopsapi.Webhook, error) {
	r, err := doJSON[commonopsapi.WebhookListResponse](c, ctx, http.MethodGet, "/v1/ops/webhooks", true, nil)
	return r.Webhooks, err
}

// UpsertWebhook 创建或更新出站通知 Webhook。
func (c *Client) UpsertWebhook(ctx context.Context, req commonopsapi.WebhookUpsertRequest) (commonopsapi.Webhook, error) {
	return doJSON[commonopsapi.Webhook](c, ctx, http.MethodPost, "/v1/ops/webhooks", true, req)
}

// DeleteWebhook 删除指定 ID 的出站通知 Webhook。
func (c *Client) DeleteWebhook(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/ops/webhooks/"+url.PathEscape(strings.TrimSpace(id)), true, nil, nil)
}

// TestWebhook 触发指定 ID 的出站通知 Webhook 单次测试投递。
func (c *Client) TestWebhook(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/ops/webhooks/"+url.PathEscape(strings.TrimSpace(id))+"/test", true, nil, nil)
}

// do 执行底层 HTTP 请求、Bearer 鉴权头注入、错误脱敏与响应解析。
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

// formatAPIError 将服务端 HTTP >= 400 的响应体格式化为中文错误文案。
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
