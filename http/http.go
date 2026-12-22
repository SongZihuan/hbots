package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	stdhttp "net/http"
)

var blockedNets = []*net.IPNet{
	mustCIDR("0.0.0.0/8"),
	mustCIDR("100.64.0.0/10"),
	mustCIDR("192.0.0.0/24"),
	mustCIDR("192.0.2.0/24"),
	mustCIDR("198.18.0.0/15"),
	mustCIDR("198.51.100.0/24"),
	mustCIDR("203.0.113.0/24"),
	mustCIDR("240.0.0.0/4"),
	mustCIDR("64:ff9b::/96"),
	mustCIDR("64:ff9b:1::/48"),
	mustCIDR("2001:db8::/32"),
}

const (
	defaultTimeout          = 30 * time.Second
	defaultMaxResponseBytes = 1 << 20
)

type SecretRule struct {
	Hosts        []string
	PathPrefixes []string
}

type Config struct {
	Timeout          time.Duration
	MaxResponseBytes int64
	SecretRules      map[string]SecretRule
}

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
	Method           string
	URL              string
	Query            url.Values
	Header           stdhttp.Header
	SecretHeaders    map[string]string
	Body             []byte
	Timeout          time.Duration
	DisableRedirects bool
}

type Response struct {
	StatusCode int
	Header     stdhttp.Header
	Body       []byte
}

type Client struct {
	cfg       Config
	secrets   SecretResolver
	Transport stdhttp.RoundTripper
	safe      stdhttp.RoundTripper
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
	return &Client{cfg: cfg, secrets: secrets, safe: publicTransport()}, nil
}

func (c *Client) Do(ctx context.Context, in Request) (*Response, error) {
	released := map[string]string{}
	resp, err := c.do(ctx, in, released)
	if err != nil {
		return nil, &redactedError{msg: redact(err.Error(), released), err: err}
	}
	return resp, nil
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

func (c *Client) do(ctx context.Context, in Request, released map[string]string) (*Response, error) {
	if in.Timeout < 0 {
		return nil, fmt.Errorf("timeout must be >= 0, got %s", in.Timeout)
	}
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
	timeout := c.cfg.Timeout
	if in.Timeout > 0 {
		timeout = in.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := stdhttp.NewRequestWithContext(ctx, in.Method, finalURL, bytes.NewReader(in.Body))
	if err != nil {
		return nil, err
	}
	req.Header = header
	req.Header.Del("Accept-Encoding")
	res, err := (&stdhttp.Client{Timeout: timeout, Transport: c.roundTripper(), CheckRedirect: c.checkRedirect(names, in.DisableRedirects)}).Do(req)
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

func (c *Client) roundTripper() stdhttp.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	if c.safe != nil {
		return c.safe
	}
	return publicTransport()
}

func publicTransport() stdhttp.RoundTripper {
	base, ok := stdhttp.DefaultTransport.(*stdhttp.Transport)
	if !ok {
		return stdhttp.DefaultTransport
	}
	transport := base.Clone()
	transport.Proxy = nil
	transport.DialContext = safeDialContext
	return transport
}

func safeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	for _, ip := range ips {
		if blockedIP(ip.IP) {
			return nil, fmt.Errorf("blocked non-public address %s", ip.IP)
		}
	}
	var last error
	dialer := net.Dialer{}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	unmapped := net.IP(addr.AsSlice())
	if unmapped.Equal(net.IPv4bcast) {
		return true
	}
	for _, network := range blockedNets {
		if network.Contains(unmapped) {
			return true
		}
	}
	return false
}

func mustCIDR(raw string) *net.IPNet {
	_, network, err := net.ParseCIDR(raw)
	if err != nil {
		panic(err)
	}
	return network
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

func (c *Client) checkRedirect(names map[string]struct{}, disable bool) func(*stdhttp.Request, []*stdhttp.Request) error {
	return func(req *stdhttp.Request, via []*stdhttp.Request) error {
		if disable {
			return stdhttp.ErrUseLastResponse
		}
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
	_, _ = walkTemplates(in.URL, add, nil, nil)
	for _, values := range in.Header {
		for _, value := range values {
			_, _ = walkTemplates(value, add, nil, nil)
		}
	}
	for _, values := range in.Query {
		for _, value := range values {
			_, _ = walkTemplates(value, add, nil, nil)
		}
	}
	return seen
}

func inject(in Request, released map[string]string) (string, stdhttp.Header, error) {
	finalURL, err := injectURL(in.URL, released)
	if err != nil {
		return "", nil, err
	}
	finalURL, err = applyQuery(finalURL, in.Query, released)
	if err != nil {
		return "", nil, err
	}
	header := make(stdhttp.Header, len(in.Header)+len(in.SecretHeaders))
	for key, values := range in.Header {
		for _, value := range values {
			resolved, err := walkTemplates(value, nil, released, nil)
			if err != nil {
				return "", nil, err
			}
			header.Add(key, resolved)
		}
	}
	for key, name := range in.SecretHeaders {
		header.Set(key, released[strings.TrimSpace(name)])
	}
	return finalURL, header, nil
}

func applyQuery(raw string, query url.Values, released map[string]string) (string, error) {
	if len(query) == 0 {
		return raw, nil
	}
	target, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	merged := target.Query()
	for key, values := range query {
		for _, value := range values {
			resolved, err := walkTemplates(value, nil, released, nil)
			if err != nil {
				return "", err
			}
			merged.Add(key, resolved)
		}
	}
	target.RawQuery = merged.Encode()
	return target.String(), nil
}

func injectURL(raw string, released map[string]string) (string, error) {
	raw = strings.TrimSpace(raw)
	beforeFrag, frag, hasFrag := strings.Cut(raw, "#")
	pathPart, queryPart, hasQuery := strings.Cut(beforeFrag, "?")
	pathPart, err := walkTemplates(pathPart, nil, released, url.PathEscape)
	if err != nil {
		return "", err
	}
	if hasQuery {
		queryPart, err = walkTemplates(queryPart, nil, released, url.QueryEscape)
		if err != nil {
			return "", err
		}
		pathPart += "?" + queryPart
	}
	if hasFrag {
		pathPart += "#" + frag
	}
	return pathPart, nil
}

func walkTemplates(s string, add func(string), released map[string]string, escape func(string) string) (string, error) {
	var b strings.Builder
	for {
		before, rest, found := strings.Cut(s, "{{secret:")
		if !found {
			b.WriteString(s)
			return b.String(), nil
		}
		b.WriteString(before)
		rawName, after, found := strings.Cut(rest, "}}")
		if !found {
			return "", fmt.Errorf("unterminated secret template")
		}
		name := strings.TrimSpace(rawName)
		if add != nil {
			add(name)
		} else if escape != nil {
			b.WriteString(escape(released[name]))
		} else {
			b.WriteString(released[name])
		}
		s = after
	}
}

func redact(s string, released map[string]string) string {
	type candidate struct {
		form  string
		token string
	}
	cands := make([]candidate, 0, len(released)*4)
	for name, value := range released {
		if value == "" {
			continue
		}
		token := "<redacted:" + name + ">"
		for _, form := range secretForms(value) {
			cands = append(cands, candidate{form: form, token: token})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if len(cands[i].form) != len(cands[j].form) {
			return len(cands[i].form) > len(cands[j].form)
		}
		return cands[i].form < cands[j].form
	})
	for _, cand := range cands {
		s = strings.ReplaceAll(s, cand.form, cand.token)
	}
	return s
}

func secretForms(value string) []string {
	forms := []string{value, url.QueryEscape(value), url.PathEscape(value), jsonEscape(value)}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(forms))
	for _, form := range forms {
		if form == "" {
			continue
		}
		if _, ok := seen[form]; ok {
			continue
		}
		seen[form] = struct{}{}
		out = append(out, form)
	}
	return out
}

func jsonEscape(value string) string {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) < 2 {
		return value
	}
	return string(raw[1 : len(raw)-1])
}

func redactHeader(header stdhttp.Header, released map[string]string) stdhttp.Header {
	out := header.Clone()
	if out == nil {
		return stdhttp.Header{}
	}
	for key, values := range out {
		for i, value := range values {
			values[i] = redact(value, released)
		}
		out[key] = values
	}
	return out
}

func hostAllowed(target *url.URL, hosts []string) bool {
	reqHost, reqPort := target.Hostname(), target.Port()
	if reqPort == "" {
		reqPort = "443"
	}
	for _, allowed := range hosts {
		allowed = strings.TrimSpace(allowed)
		host, port, err := net.SplitHostPort(allowed)
		if err != nil {
			allowed = strings.Trim(allowed, "[]")
		}
		if (err != nil && strings.EqualFold(reqHost, allowed)) || (err == nil && strings.EqualFold(reqHost, host) && reqPort == port) {
			return true
		}
	}
	return false
}

func sameOrigin(a, b *url.URL) bool {
	ap, bp := a.Port(), b.Port()
	if ap == "" {
		ap = "443"
	}
	if bp == "" {
		bp = "443"
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && ap == bp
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
	if raw == "" || raw[0] != '/' {
		raw = "/" + strings.TrimPrefix(raw, "/")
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
