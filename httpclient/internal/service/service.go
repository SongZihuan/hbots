package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	stdhttp "net/http"
	"net/url"
	"strings"
	"time"
)

// Request 描述一次受控出站 HTTPS 请求参数。
type Request struct {
	Method           string
	URL              string
	URLTemplate      *SecretTemplate
	Query            url.Values
	SecretQuery      map[string]SecretTemplate
	Header           stdhttp.Header
	SecretHeaders    map[string]SecretTemplate
	Body             []byte
	BodyTemplate     *SecretTemplate
	Timeout          time.Duration
	DisableRedirects bool
}

// Response 描述已脱敏且受大小限制的出站 HTTPS 响应。
type Response struct {
	StatusCode int
	Header     stdhttp.Header
	Body       []byte
}

// Service 提供带 SSRF 防护、延迟密钥注入与脱敏能力的出站 HTTPS 客户端。
type Service struct {
	cfg       Config
	secrets   SecretResolver
	Transport stdhttp.RoundTripper
	safe      stdhttp.RoundTripper
}

// New 校验配置并创建受控出站 HTTPS 服务实例。
func New(cfg Config, secrets SecretResolver) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = defaultMaxResponseBytes
	}
	return &Service{cfg: cfg, secrets: secrets, safe: publicTransport()}, nil
}

// Do 执行一次受控出站 HTTPS 请求，并对错误文本执行密钥脱敏。
func (c *Service) Do(ctx context.Context, in Request) (*Response, error) {
	released := map[string]string{}
	resp, err := c.do(ctx, in, released)
	if err != nil {
		return nil, &redactedError{msg: redact(err.Error(), released), err: err}
	}
	return resp, nil
}

// do 执行请求校验、路径护栏检查、密钥释放注入、发送与响应脱敏。
func (c *Service) do(ctx context.Context, in Request, released map[string]string) (*Response, error) {
	if in.Timeout < 0 {
		return nil, fmt.Errorf("timeout must be >= 0, got %s", in.Timeout)
	}
	if in.Body != nil && in.BodyTemplate != nil {
		return nil, fmt.Errorf("body and body template cannot both be set")
	}
	rawURL, urlTpl, err := requestURL(in)
	if err != nil {
		return nil, err
	}
	refs, err := collectRefs(in)
	if err != nil {
		return nil, err
	}
	staticRaw := rawURL
	if urlTpl != nil {
		staticRaw = strings.ReplaceAll(urlTpl.Template, "{}", "x")
	}
	target, err := parseHTTPS(staticRaw)
	if err != nil {
		return nil, err
	}
	if err := guardPath(target); err != nil {
		return nil, err
	}
	if err := c.release(ctx, refs, released); err != nil {
		return nil, err
	}
	finalURL, header, body, err := inject(in, rawURL, urlTpl, released)
	if err != nil {
		return nil, err
	}
	parsed, err := parseHTTPS(finalURL)
	if err != nil {
		return nil, err
	}
	if err := guardPath(parsed); err != nil {
		return nil, err
	}
	timeout := c.cfg.Timeout
	if in.Timeout > 0 {
		timeout = in.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := stdhttp.NewRequestWithContext(ctx, in.Method, finalURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = header
	req.Header.Del("Accept-Encoding")
	res, err := (&stdhttp.Client{Timeout: timeout, Transport: c.roundTripper(), CheckRedirect: checkRedirect(in.DisableRedirects)}).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, c.cfg.MaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > c.cfg.MaxResponseBytes {
		return nil, fmt.Errorf("response exceeds max_response_bytes %d", c.cfg.MaxResponseBytes)
	}
	return &Response{StatusCode: res.StatusCode, Header: redactHeader(res.Header, released), Body: []byte(redact(string(raw), released))}, nil
}

// roundTripper 返回实际使用的 HTTP 传输器，优先采用自定义 Transport。
func (c *Service) roundTripper() stdhttp.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	if c.safe != nil {
		return c.safe
	}
	return publicTransport()
}
