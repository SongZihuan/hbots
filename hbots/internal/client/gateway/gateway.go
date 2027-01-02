package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/common/gateapi"
)

const (
	// DefaultBaseURL 是未指定服务端地址时的默认执行面地址。
	DefaultBaseURL = "http://127.0.0.1:8080"
	// DefaultTimeout 是未指定超时时间时的默认 HTTP 请求超时。
	DefaultTimeout = 30 * time.Second
)

// Config 配置底层 BotGate 执行面 HTTP 客户端。
type Config struct {
	// BaseURL 是服务端执行面基础地址。
	BaseURL string
	// Token 是普通用户访问令牌（Bearer）。
	Token string
	// Timeout 是单次请求超时时间。
	Timeout time.Duration
	// HTTPClient 是可选的自定义 HTTP 客户端。
	HTTPClient *http.Client
}

// Client 是面向 BotGate /v1/* 与 /healthz 接口的底层协议客户端。
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// Response 保存服务端返回的原始 HTTP 状态码与响应体。
type Response struct {
	StatusCode int
	Body       []byte
}

// PrettyJSON 在响应体为合法 JSON 时返回缩进格式化字符串，否则原样返回文本。
func (r *Response) PrettyJSON() string {
	if r == nil {
		return ""
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, r.Body, "", "  ") == nil {
		return pretty.String()
	}
	return string(r.Body)
}

// Decode 将响应体 JSON 解码到 v。
func (r *Response) Decode(v any) error {
	if r == nil {
		return fmt.Errorf("nil response")
	}
	return json.Unmarshal(r.Body, v)
}

// DecodeExecute 将执行面响应体解码为 [gateapi.ExecuteResponse]。
func (r *Response) DecodeExecute() (gateapi.ExecuteResponse, error) {
	var out gateapi.ExecuteResponse
	if err := r.Decode(&out); err != nil {
		return gateapi.ExecuteResponse{}, err
	}
	return out, nil
}

// APIError 表示服务端返回了 HTTP 状态码 >= 400 的响应。
type APIError struct {
	StatusCode int
	Body       []byte
}

// Error 返回包含 HTTP 状态码的错误描述。
func (e *APIError) Error() string {
	return fmt.Sprintf("server returned HTTP %d", e.StatusCode)
}

// New 根据 cfg 构造 [*Client]，并对空 BaseURL 和非正 Timeout 应用默认值。
func New(cfg Config) *Client {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	hc := cfg.HTTPClient
	if hc == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{
		baseURL:    baseURL,
		token:      cfg.Token,
		httpClient: hc,
	}
}

// WithToken 返回携带指定 Bearer 令牌的浅拷贝客户端。
func (c *Client) WithToken(token string) *Client {
	cp := *c
	cp.token = token
	return &cp
}

// Command 通过 POST /v1/command 调用命令型流水线。
func (c *Client) Command(ctx context.Context, pipeline string, inputs map[string]any) (*Response, error) {
	return c.doJSON(ctx, http.MethodPost, "/v1/command", true, gateapi.ExecuteRequest{
		Pipeline: pipeline,
		Inputs:   inputs,
	})
}

// Query 通过 POST /v1/query 调用只读查询型流水线。
func (c *Client) Query(ctx context.Context, pipeline string, inputs map[string]any) (*Response, error) {
	return c.doJSON(ctx, http.MethodPost, "/v1/query", true, gateapi.ExecuteRequest{
		Pipeline: pipeline,
		Inputs:   inputs,
	})
}

// Healthz 通过 GET /healthz 检查服务端可用性。
func (c *Client) Healthz(ctx context.Context) (*Response, error) {
	return c.doJSON(ctx, http.MethodGet, "/healthz", false, nil)
}

// doJSON 发送 JSON 请求并按需附加 Bearer 令牌头，将 >=400 响应包装为 [*APIError]。
func (c *Client) doJSON(ctx context.Context, method, path string, withAuth bool, payload any) (*Response, error) {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withAuth && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	out := &Response{
		StatusCode: resp.StatusCode,
		Body:       respBytes,
	}
	if resp.StatusCode >= 400 {
		return out, &APIError{
			StatusCode: resp.StatusCode,
			Body:       respBytes,
		}
	}
	return out, nil
}
