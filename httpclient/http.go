// Package httpclient is the controlled outbound HTTPS client.
//
// Callers populate Config in process and inject a contract.ValueResolver for
// last-moment secret release. This package does not read configuration files
// or environment variables, and it does not import botgate, hbots, or sibling
// subsystems.
package httpclient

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

	"github.com/SongZihuan/hbots/contract"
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
	Secrets          map[string]SecretRule
}

func (c Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout must be >= 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes < 0 {
		return fmt.Errorf("max_response_bytes must be >= 0, got %d", c.MaxResponseBytes)
	}
	for name, rule := range c.Secrets {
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

func canonicalName(ref contract.SecretRef) string {
	if ref.Namespace != "" {
		return ref.Namespace + "." + ref.Key
	}
	return ref.Key
}

// RefTemplate wraps a single SecretRef as a one-placeholder SecretTemplate.
func RefTemplate(ref contract.SecretRef) contract.SecretTemplate {
	return contract.SecretTemplate{Template: "{}", Refs: []contract.SecretRef{ref}}
}

func validateTemplate(t contract.SecretTemplate) error {
	if strings.Count(t.Template, "{}") != len(t.Refs) {
		return fmt.Errorf("secret template placeholder count must match refs")
	}
	for _, ref := range t.Refs {
		if strings.TrimSpace(ref.Key) == "" {
			return fmt.Errorf("secret ref key is required")
		}
	}
	return nil
}

type Request struct {
	Method           string
	URL              string
	URLTemplate      *contract.SecretTemplate
	Query            url.Values
	SecretQuery      map[string]contract.SecretTemplate
	Header           stdhttp.Header
	SecretHeaders    map[string]contract.SecretTemplate
	Body             []byte
	BodyTemplate     *contract.SecretTemplate
	Timeout          time.Duration
	DisableRedirects bool
}

type Response struct {
	StatusCode int
	Header     stdhttp.Header
	Body       []byte
}

type Service struct {
	cfg       Config
	secrets   contract.ValueResolver
	Transport stdhttp.RoundTripper
	safe      stdhttp.RoundTripper
}

func New(cfg Config, secrets contract.ValueResolver) (*Service, error) {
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

func (c *Service) Do(ctx context.Context, in Request) (*Response, error) {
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
	if err := c.guard(refs, target); err != nil {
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
	if err := c.guard(refs, parsed); err != nil {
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
	res, err := (&stdhttp.Client{Timeout: timeout, Transport: c.roundTripper(), CheckRedirect: c.checkRedirect(refs, in.DisableRedirects)}).Do(req)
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

func (c *Service) roundTripper() stdhttp.RoundTripper {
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

func (c *Service) guard(refs map[string]contract.SecretRef, target *url.URL) error {
	reqPath, err := cleanPath(target.EscapedPath())
	if err != nil {
		return err
	}
	for name := range refs {
		rule, ok := c.cfg.Secrets[name]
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

func (c *Service) release(ctx context.Context, refs map[string]contract.SecretRef, released map[string]string) error {
	if len(refs) > 0 && c.secrets == nil {
		return fmt.Errorf("secret resolver is required")
	}
	for name, ref := range refs {
		value, err := c.secrets.Get(ctx, ref.Namespace, ref.Key)
		if err != nil {
			return err
		}
		released[name] = value
	}
	return nil
}

func (c *Service) checkRedirect(refs map[string]contract.SecretRef, disable bool) func(*stdhttp.Request, []*stdhttp.Request) error {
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
		return c.guard(refs, req.URL)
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

func requestURL(in Request) (string, *contract.SecretTemplate, error) {
	if strings.TrimSpace(in.URL) != "" && in.URLTemplate != nil {
		return "", nil, fmt.Errorf("url and url template cannot both be set")
	}
	if in.URLTemplate != nil {
		if err := validateTemplate(*in.URLTemplate); err != nil {
			return "", nil, err
		}
		if err := rejectPlaceholderAuthority(in.URLTemplate.Template); err != nil {
			return "", nil, err
		}
		return in.URLTemplate.Template, in.URLTemplate, nil
	}
	if strings.TrimSpace(in.URL) == "" {
		return "", nil, fmt.Errorf("url is required")
	}
	return in.URL, nil, nil
}

func rejectPlaceholderAuthority(raw string) error {
	rest := strings.TrimSpace(raw)
	if i := strings.Index(rest, "://"); i >= 0 {
		if strings.Contains(rest[:i], "{}") {
			return fmt.Errorf("secret placeholder is not allowed in scheme, userinfo, host, or port")
		}
		rest = rest[i+3:]
	}
	authority, _, _ := strings.Cut(rest, "/")
	authority, _, _ = strings.Cut(authority, "?")
	authority, _, _ = strings.Cut(authority, "#")
	if strings.Contains(authority, "{}") {
		return fmt.Errorf("secret placeholder is not allowed in scheme, userinfo, host, or port")
	}
	return nil
}

func collectRefs(in Request) (map[string]contract.SecretRef, error) {
	refs := map[string]contract.SecretRef{}
	add := func(tpl contract.SecretTemplate) error {
		if err := validateTemplate(tpl); err != nil {
			return err
		}
		for _, ref := range tpl.Refs {
			refs[canonicalName(ref)] = ref
		}
		return nil
	}
	if in.URLTemplate != nil {
		if err := add(*in.URLTemplate); err != nil {
			return nil, err
		}
	}
	for _, tpl := range in.SecretQuery {
		if err := add(tpl); err != nil {
			return nil, err
		}
	}
	for _, tpl := range in.SecretHeaders {
		if err := add(tpl); err != nil {
			return nil, err
		}
	}
	if in.BodyTemplate != nil {
		if err := add(*in.BodyTemplate); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

func inject(in Request, rawURL string, urlTpl *contract.SecretTemplate, released map[string]string) (string, stdhttp.Header, []byte, error) {
	finalURL := rawURL
	if urlTpl != nil {
		rendered, err := renderURL(*urlTpl, released)
		if err != nil {
			return "", nil, nil, err
		}
		finalURL = rendered
	}
	finalURL, err := applyQuery(finalURL, in.Query, in.SecretQuery, released)
	if err != nil {
		return "", nil, nil, err
	}
	header := in.Header.Clone()
	if header == nil {
		header = make(stdhttp.Header)
	}
	for key, tpl := range in.SecretHeaders {
		value, err := render(tpl, released, nil)
		if err != nil {
			return "", nil, nil, err
		}
		if strings.ContainsAny(value, "\r\n") {
			return "", nil, nil, fmt.Errorf("secret header %q contains CR or LF", key)
		}
		header.Set(key, value)
	}
	body := in.Body
	if in.BodyTemplate != nil {
		rendered, err := render(*in.BodyTemplate, released, nil)
		if err != nil {
			return "", nil, nil, err
		}
		body = []byte(rendered)
	}
	return finalURL, header, body, nil
}

func applyQuery(raw string, query url.Values, secretQuery map[string]contract.SecretTemplate, released map[string]string) (string, error) {
	if len(query) == 0 && len(secretQuery) == 0 {
		return raw, nil
	}
	target, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	extra := make(url.Values, len(query)+len(secretQuery))
	for key, values := range query {
		for _, value := range values {
			extra.Add(key, value)
		}
	}
	for key, tpl := range secretQuery {
		value, err := render(tpl, released, nil)
		if err != nil {
			return "", err
		}
		extra.Add(key, value)
	}
	encoded := extra.Encode()
	if encoded == "" {
		return raw, nil
	}
	if target.RawQuery == "" {
		target.RawQuery = encoded
	} else {
		target.RawQuery += "&" + encoded
	}
	return target.String(), nil
}

func renderURL(tpl contract.SecretTemplate, released map[string]string) (string, error) {
	var b strings.Builder
	inQuery := false
	refi := 0
	rest := tpl.Template
	for {
		before, after, found := strings.Cut(rest, "{}")
		if strings.Contains(before, "?") {
			inQuery = true
		}
		b.WriteString(before)
		if !found {
			return b.String(), nil
		}
		if refi >= len(tpl.Refs) {
			return "", fmt.Errorf("secret template placeholder count must match refs")
		}
		value := released[canonicalName(tpl.Refs[refi])]
		if inQuery {
			b.WriteString(url.QueryEscape(value))
		} else {
			b.WriteString(url.PathEscape(value))
		}
		refi++
		rest = after
	}
}

func render(tpl contract.SecretTemplate, released map[string]string, escape func(string) string) (string, error) {
	if err := validateTemplate(tpl); err != nil {
		return "", err
	}
	var b strings.Builder
	rest := tpl.Template
	for _, ref := range tpl.Refs {
		before, after, found := strings.Cut(rest, "{}")
		if !found {
			return "", fmt.Errorf("secret template placeholder count must match refs")
		}
		b.WriteString(before)
		value := released[canonicalName(ref)]
		if escape != nil {
			value = escape(value)
		}
		b.WriteString(value)
		rest = after
	}
	b.WriteString(rest)
	return b.String(), nil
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
