// Package http is the controlled outbound HTTPS subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package http

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path"
	"strings"
	"time"

	stdhttp "net/http"
)

const defaultTimeout, defaultMaxResponseBytes = 30 * time.Second, 1 << 20

type SecretRule struct {
	Hosts        []string
	PathPrefixes []string
}

// Config is the pure Go configuration for the http subsystem.
type Config struct {
	Timeout          time.Duration
	MaxResponseBytes int64
	SecretRules      map[string]SecretRule
}

// Validate checks http configuration invariants.
func (c Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout must be >= 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes < 0 {
		return fmt.Errorf("max_response_bytes must be >= 0, got %d", c.MaxResponseBytes)
	}
	for name, rule := range c.SecretRules {
		if strings.TrimSpace(name) == "" || len(rule.Hosts) == 0 {
			return fmt.Errorf("secret rule %q requires a name and hosts", name)
		}
		for _, prefix := range rule.PathPrefixes {
			if _, err := cleanPath(prefix); err != nil || strings.TrimSpace(prefix) == "" {
				return fmt.Errorf("secret %q path prefix %q is invalid", name, prefix)
			}
		}
	}
	return nil
}

type SecretResolver interface {
	Get(ctx context.Context, key string) (string, error)
}

type Request struct {
	Method        string
	URL           string
	Header        map[string]string
	SecretHeaders map[string]string
	Body          []byte
}

type Response struct {
	StatusCode int
	Body       []byte
}

type Client struct {
	cfg       Config
	secrets   SecretResolver
	Transport stdhttp.RoundTripper
}

func New(cfg Config, secrets SecretResolver) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = defaultMaxResponseBytes
	}
	return &Client{cfg: cfg, secrets: secrets}, nil
}

func (c *Client) Do(ctx context.Context, in Request) (*Response, error) {
	released := map[string]string{}
	resp, err := c.do(ctx, in, released)
	if err != nil {
		return nil, errors.New(redact(err.Error(), released))
	}
	return resp, nil
}

func (c *Client) do(ctx context.Context, in Request, released map[string]string) (*Response, error) {
	target, err := parseHTTPS(in.URL)
	if err != nil {
		return nil, err
	}
	names := collectSecrets(in)
	if err := c.guard(names, target); err != nil {
		return nil, err
	}
	if err := c.release(ctx, names, released); err != nil {
		return nil, err
	}
	finalURL, header, err := inject(in, released)
	if err != nil {
		return nil, err
	}
	parsed, err := parseHTTPS(finalURL)
	if err != nil {
		return nil, err
	}
	if err := c.guard(names, parsed); err != nil {
		return nil, err
	}
	if in.Method == "" {
		in.Method = stdhttp.MethodGet
	}
	req, err := stdhttp.NewRequestWithContext(ctx, in.Method, finalURL, bytes.NewReader(in.Body))
	if err != nil {
		return nil, err
	}
	req.Header = header
	res, err := (&stdhttp.Client{Timeout: c.cfg.Timeout, Transport: c.Transport, CheckRedirect: c.checkRedirect(names)}).Do(req)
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
	return &Response{StatusCode: res.StatusCode, Body: []byte(redact(string(raw), released))}, nil
}

func (c *Client) guard(names map[string]struct{}, target *url.URL) error {
	reqPath, err := cleanPath(target.EscapedPath())
	if err != nil {
		return err
	}
	for name := range names {
		rule, ok := c.cfg.SecretRules[name]
		if !ok {
			return fmt.Errorf("secret %q is not bound to a destination rule", name)
		}
		if !hostAllowed(target, rule.Hosts) {
			return fmt.Errorf("secret %q is not allowed for host %q", name, target.Host)
		}
		if !pathAllowed(reqPath, rule.PathPrefixes) {
			return fmt.Errorf("secret %q is not allowed for path %q", name, reqPath)
		}
	}
	return nil
}

func (c *Client) release(ctx context.Context, names map[string]struct{}, released map[string]string) error {
	if len(names) > 0 && c.secrets == nil {
		return fmt.Errorf("secret resolver is required")
	}
	for name := range names {
		value, err := c.secrets.Get(ctx, name)
		if err != nil {
			return err
		}
		released[name] = value
	}
	return nil
}

func (c *Client) checkRedirect(names map[string]struct{}) func(*stdhttp.Request, []*stdhttp.Request) error {
	return func(req *stdhttp.Request, via []*stdhttp.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https") || req.URL.Hostname() == "" {
			return fmt.Errorf("redirect target must be https with a host")
		}
		if !sameOrigin(via[0].URL, req.URL) {
			return fmt.Errorf("redirect to different host is not allowed")
		}
		return c.guard(names, req.URL)
	}
}

func parseHTTPS(raw string) (*url.URL, error) {
	target, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(target.Scheme, "https") || target.Hostname() == "" {
		return nil, fmt.Errorf("only https URLs with a host are allowed")
	}
	return target, nil
}

func collectSecrets(in Request) map[string]struct{} {
	seen := map[string]struct{}{}
	add := func(name string) {
		if name = strings.TrimSpace(name); name != "" {
			seen[name] = struct{}{}
		}
	}
	for _, name := range in.SecretHeaders {
		add(name)
	}
	_, _ = walkTemplates(in.URL, add, nil)
	for _, value := range in.Header {
		_, _ = walkTemplates(value, add, nil)
	}
	return seen
}

func inject(in Request, released map[string]string) (string, stdhttp.Header, error) {
	finalURL, err := walkTemplates(in.URL, nil, released)
	if err != nil {
		return "", nil, err
	}
	header := make(stdhttp.Header, len(in.Header)+len(in.SecretHeaders))
	for key, value := range in.Header {
		resolved, err := walkTemplates(value, nil, released)
		if err != nil {
			return "", nil, err
		}
		header.Set(key, resolved)
	}
	for key, name := range in.SecretHeaders {
		header.Set(key, released[strings.TrimSpace(name)])
	}
	return finalURL, header, nil
}

func walkTemplates(s string, add func(string), released map[string]string) (string, error) {
	var b strings.Builder
	for {
		before, rest, found := strings.Cut(s, "{{secret:")
		if !found {
			b.WriteString(s)
			return b.String(), nil
		}
		b.WriteString(before)
		name, after, found := strings.Cut(rest, "}}")
		if !found {
			return "", fmt.Errorf("unterminated secret template")
		}
		s = after
		name = strings.TrimSpace(name)
		if add != nil {
			add(name)
		} else {
			b.WriteString(released[name])
		}
	}
}

func redact(s string, released map[string]string) string {
	for name, value := range released {
		if value != "" {
			s = strings.ReplaceAll(s, value, "<redacted:"+name+">")
		}
	}
	return s
}

func hostAllowed(target *url.URL, hosts []string) bool {
	reqHost, reqPort := target.Hostname(), target.Port()
	if reqPort == "" {
		reqPort = "443"
	}
	for _, allowed := range hosts {
		allowed = strings.TrimSpace(allowed)
		host, port, err := net.SplitHostPort(allowed)
		if (err != nil && strings.EqualFold(reqHost, allowed)) || (err == nil && strings.EqualFold(reqHost, host) && reqPort == port) {
			return true
		}
	}
	return false
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		return "443"
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func pathAllowed(reqPath string, prefixes []string) bool {
	for _, prefix := range prefixes {
		cleaned, err := cleanPath(prefix)
		if err == nil && (cleaned == "/" || reqPath == cleaned || strings.HasPrefix(reqPath, cleaned+"/")) {
			return true
		}
	}
	return len(prefixes) == 0
}

func cleanPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "/"
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return "", err
	}
	if strings.Contains("/"+decoded+"/", "/../") {
		return "", fmt.Errorf("path must not contain parent directory segments")
	}
	return path.Clean(decoded), nil
}
