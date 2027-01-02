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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SongZihuan/hbots/auth"
)

// CIMD 文档请求超时、响应体上限、缓存有效期与最大缓存条数常量。
const (
	cimdTimeout         = 5 * time.Second
	maxCIMDBodyBytes    = 64 << 10
	cimdCacheTTL        = 5 * time.Minute
	maxCIMDCacheEntries = 128
)

// reservedCIMDPrefixes 定义禁止 CIMD 访问的保留网段，defaultCIMDClient 为默认安全客户端。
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

// cimdCacheEntry 保存单条已解析 CIMD 客户端元数据及其过期时间。
type cimdCacheEntry struct {
	client    auth.OAuthClient
	expiresAt time.Time
}

// ClientResolver 通过 CIMD 解析 https client_id（带 SSRF 防护与内存缓存），
// 其余 client_id 委托给 [auth.Service] 查询。
type ClientResolver struct {
	auth       *auth.Service
	mu         sync.Mutex
	cache      []cimdCacheEntry
	httpClient *http.Client
	now        func() time.Time
}

// NewClientResolver 构造基于 authSvc 的 [ClientResolver]。
func NewClientResolver(authSvc *auth.Service) *ClientResolver {
	return &ClientResolver{auth: authSvc}
}

// nowTime 返回当前 UTC 时间，测试可通过 now 字段注入时钟。
func (r *ClientResolver) nowTime() time.Time {
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now().UTC()
}

// Resolve 解析 https client_id（CIMD）或回退查询 DCR 存储。
func (r *ClientResolver) Resolve(ctx context.Context, clientID string) (auth.OAuthClient, error) {
	if strings.HasPrefix(clientID, "https://") {
		return r.resolveCIMDClient(ctx, clientID)
	}
	if r == nil || r.auth == nil {
		return auth.OAuthClient{}, auth.ErrOAuthClientNotFound
	}
	return r.auth.GetOAuthClient(clientID)
}

// resolveCIMDClient 安全抓取、校验并缓存远端 CIMD 客户端元数据文档。
func (r *ClientResolver) resolveCIMDClient(ctx context.Context, clientID string) (auth.OAuthClient, error) {
	if _, err := validateCIMDURL(clientID); err != nil {
		return auth.OAuthClient{}, err
	}
	if r != nil {
		if c, ok := r.getCache(clientID); ok {
			return c, nil
		}
	}
	hc := defaultCIMDClient
	if r != nil && r.httpClient != nil {
		hc = r.httpClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return auth.OAuthClient{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return auth.OAuthClient{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return auth.OAuthClient{}, errors.New("CIMD 文档请求失败")
	}
	if ct := strings.TrimSpace(resp.Header.Get("Content-Type")); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
			return auth.OAuthClient{}, errors.New("CIMD 响应 Content-Type 非 JSON")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCIMDBodyBytes+1))
	if err != nil || len(raw) > maxCIMDBodyBytes {
		return auth.OAuthClient{}, errors.New("CIMD 响应无效或超过 64 KiB 上限")
	}
	var doc auth.OAuthClient
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &doc) != nil {
		return auth.OAuthClient{}, errors.New("CIMD 响应不是合法 JSON 对象")
	}
	if doc.ClientID != clientID {
		return auth.OAuthClient{}, errors.New("CIMD client_id 与请求 URL 不一致")
	}
	if err := auth.ValidateOAuthRedirectURIs(doc.RedirectURIs); err != nil {
		return auth.OAuthClient{}, err
	}
	if m := strings.TrimSpace(doc.TokenEndpointAuthMethod); m != "" && m != "none" {
		return auth.OAuthClient{}, errors.New("CIMD 仅支持 token_endpoint_auth_method=none")
	}
	if doc.GrantTypes != nil && !slices.Contains(doc.GrantTypes, "authorization_code") {
		return auth.OAuthClient{}, errors.New("CIMD grant_types 必须包含 authorization_code")
	}
	if doc.ResponseTypes != nil && !slices.Contains(doc.ResponseTypes, "code") {
		return auth.OAuthClient{}, errors.New("CIMD response_types 必须包含 code")
	}
	name := strings.TrimSpace(doc.ClientName)
	if utf8.RuneCountInString(name) > 256 {
		return auth.OAuthClient{}, errors.New("CIMD client_name 长度超过限制")
	}
	c := auth.OAuthClient{
		ClientID:                clientID,
		ClientName:              name,
		RedirectURIs:            slices.Clone(doc.RedirectURIs),
		GrantTypes:              slices.Clone(doc.GrantTypes),
		ResponseTypes:           slices.Clone(doc.ResponseTypes),
		TokenEndpointAuthMethod: "none",
	}
	if r != nil {
		r.putCache(c)
	}
	return cloneClient(c), nil
}

// validateCIMDURL 校验 CIMD client_id 必须为包含非根路径且无穿越段的 HTTPS URL。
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

// isAllowedCIMDIP 报告 IP 是否为允许 CIMD 访问的公网单播地址。
func isAllowedCIMDIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !slices.ContainsFunc(reservedCIMDPrefixes, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// newCIMDHTTPClient 构造禁止代理、禁止重定向并校验解析 IP 的专用 HTTP 客户端。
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

// cloneClient 克隆 OAuth 客户端元数据及其切片字段。
func cloneClient(c auth.OAuthClient) auth.OAuthClient {
	c.RedirectURIs = slices.Clone(c.RedirectURIs)
	c.GrantTypes = slices.Clone(c.GrantTypes)
	c.ResponseTypes = slices.Clone(c.ResponseTypes)
	return c
}

// getCache 查询内存缓存中未过期的 CIMD 客户端元数据。
func (r *ClientResolver) getCache(clientID string) (auth.OAuthClient, bool) {
	now := r.nowTime()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache = slices.DeleteFunc(r.cache, func(e cimdCacheEntry) bool { return !now.Before(e.expiresAt) })
	for _, e := range r.cache {
		if e.client.ClientID == clientID {
			return cloneClient(e.client), true
		}
	}
	return auth.OAuthClient{}, false
}

// putCache 写入或更新 CIMD 客户端元数据缓存并在超上限时淘汰最旧条目。
func (r *ClientResolver) putCache(c auth.OAuthClient) {
	now := r.nowTime()
	entry := cimdCacheEntry{client: cloneClient(c), expiresAt: now.Add(cimdCacheTTL)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache = slices.DeleteFunc(r.cache, func(e cimdCacheEntry) bool { return !now.Before(e.expiresAt) })
	for i := range r.cache {
		if r.cache[i].client.ClientID == c.ClientID {
			r.cache[i] = entry
			return
		}
	}
	if len(r.cache) >= maxCIMDCacheEntries {
		r.cache = r.cache[1:]
	}
	r.cache = append(r.cache, entry)
}
