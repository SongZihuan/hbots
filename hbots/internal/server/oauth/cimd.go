package oauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	cimdTimeout         = 5 * time.Second
	maxCIMDBodyBytes    = 64 << 10
	cimdCacheTTL        = 5 * time.Minute
	maxCIMDCacheEntries = 128
)

var (
	reservedCIMDPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("fec0::/10"),
	}
	defaultCIMDClient = newCIMDHTTPClient(isAllowedCIMDIP, nil, nil)
)

type cimdCacheEntry struct {
	client    Client
	expiresAt time.Time
}

// ResolveClient resolves an https client_id via CIMD or falls back to DCR storage.
func (s *ClientStore) ResolveClient(ctx context.Context, clientID string) (Client, error) {
	if strings.HasPrefix(clientID, "https://") {
		return s.resolveCIMDClient(ctx, clientID)
	}
	if s == nil {
		return Client{}, ErrClientNotFound
	}
	return s.GetClient(clientID)
}

func (s *ClientStore) resolveCIMDClient(ctx context.Context, clientID string) (Client, error) {
	if _, err := validateCIMDURL(clientID); err != nil {
		return Client{}, err
	}
	if s != nil {
		if c, ok := s.getCIMDCache(clientID); ok {
			return c, nil
		}
	}
	hc := defaultCIMDClient
	if s != nil && s.cimdClient != nil {
		hc = s.cimdClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return Client{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return Client{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Client{}, errors.New("CIMD 文档请求失败")
	}
	if ct := strings.TrimSpace(resp.Header.Get("Content-Type")); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
			return Client{}, errors.New("CIMD 响应 Content-Type 非 JSON")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCIMDBodyBytes+1))
	if err != nil || len(raw) > maxCIMDBodyBytes {
		return Client{}, errors.New("CIMD 响应无效或超过 64 KiB 上限")
	}
	var doc Client
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &doc) != nil {
		return Client{}, errors.New("CIMD 响应不是合法 JSON 对象")
	}
	if doc.ClientID != clientID {
		return Client{}, errors.New("CIMD client_id 与请求 URL 不一致")
	}
	if err := ValidateRedirectURIs(doc.RedirectURIs); err != nil {
		return Client{}, err
	}
	if m := strings.TrimSpace(doc.TokenEndpointAuthMethod); m != "" && m != "none" {
		return Client{}, errors.New("CIMD 仅支持 token_endpoint_auth_method=none")
	}
	if doc.GrantTypes != nil && !slices.Contains(doc.GrantTypes, "authorization_code") {
		return Client{}, errors.New("CIMD grant_types 必须包含 authorization_code")
	}
	if doc.ResponseTypes != nil && !slices.Contains(doc.ResponseTypes, "code") {
		return Client{}, errors.New("CIMD response_types 必须包含 code")
	}
	name := strings.TrimSpace(doc.ClientName)
	if utf8.RuneCountInString(name) > 256 {
		return Client{}, errors.New("CIMD client_name 长度超过限制")
	}
	c := Client{ClientID: clientID, ClientName: name, RedirectURIs: slices.Clone(doc.RedirectURIs), GrantTypes: slices.Clone(doc.GrantTypes), ResponseTypes: slices.Clone(doc.ResponseTypes), TokenEndpointAuthMethod: "none"}
	if s != nil {
		s.putCIMDCache(c)
	}
	return cloneClient(c), nil
}

func validateCIMDURL(raw string) (*url.URL, error) {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.Contains(raw, "#") || strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return nil, errors.New("无效的 CIMD client_id URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" || u.Path == "" || u.Path == "/" {
		return nil, errors.New("CIMD client_id 必须是包含非根路径的 https URL")
	}
	if slices.ContainsFunc(strings.Split(u.Path, "/"), func(seg string) bool { return seg == "." || seg == ".." }) {
		return nil, errors.New("CIMD client_id 路径非法")
	}
	return u, nil
}

func isAllowedCIMDIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !slices.ContainsFunc(reservedCIMDPrefixes, func(p netip.Prefix) bool { return p.Contains(ip) })
}

func newCIMDHTTPClient(allowIP func(netip.Addr) bool, lookup func(context.Context, string) ([]netip.Addr, error), tlsCfg *tls.Config) *http.Client {
	dialer := &net.Dialer{Timeout: cimdTimeout}
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) { return net.DefaultResolver.LookupNetIP(ctx, "ip", host) }
	}
	tr := &http.Transport{
		Proxy:           nil,
		TLSClientConfig: tlsCfg,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var ips []netip.Addr
			if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
				ips = []netip.Addr{ip}
			} else if ips, err = lookup(ctx, host); err != nil {
				return nil, err
			}
			if len(ips) == 0 || slices.ContainsFunc(ips, func(ip netip.Addr) bool { return !allowIP(ip) }) {
				return nil, errors.New("拒绝访问非公网或保留地址")
			}
			var lastErr error
			for _, ip := range ips {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}
	return &http.Client{Timeout: cimdTimeout, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func cloneClient(c Client) Client {
	c.RedirectURIs, c.GrantTypes, c.ResponseTypes = slices.Clone(c.RedirectURIs), slices.Clone(c.GrantTypes), slices.Clone(c.ResponseTypes)
	return c
}

func (s *ClientStore) getCIMDCache(clientID string) (Client, bool) {
	now := s.nowTime()
	s.cimdMu.Lock()
	defer s.cimdMu.Unlock()
	s.cimdCache = slices.DeleteFunc(s.cimdCache, func(e cimdCacheEntry) bool { return !now.Before(e.expiresAt) })
	for _, e := range s.cimdCache {
		if e.client.ClientID == clientID {
			return cloneClient(e.client), true
		}
	}
	return Client{}, false
}

func (s *ClientStore) putCIMDCache(c Client) {
	now := s.nowTime()
	entry := cimdCacheEntry{client: cloneClient(c), expiresAt: now.Add(cimdCacheTTL)}
	s.cimdMu.Lock()
	defer s.cimdMu.Unlock()
	s.cimdCache = slices.DeleteFunc(s.cimdCache, func(e cimdCacheEntry) bool { return !now.Before(e.expiresAt) })
	for i := range s.cimdCache {
		if s.cimdCache[i].client.ClientID == c.ClientID {
			s.cimdCache[i] = entry
			return
		}
	}
	if len(s.cimdCache) >= maxCIMDCacheEntries {
		s.cimdCache = s.cimdCache[1:]
	}
	s.cimdCache = append(s.cimdCache, entry)
}
