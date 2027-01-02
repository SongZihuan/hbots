package oauth

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// RequestOrigin 推导请求 r 的外部来源（scheme://host[:port]）；
// 非空 publicURL 优先，仅当 r.RemoteAddr 为回环地址时才信任转发头。
func RequestOrigin(r *http.Request, publicURL string) string {
	if p := strings.TrimRight(strings.TrimSpace(publicURL), "/"); p != "" {
		return p
	}
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(r.Host)
	if host == "" && r.URL != nil {
		host = strings.TrimSpace(r.URL.Host)
	}
	if !isLoopbackRemote(r.RemoteAddr) {
		if host == "" {
			return ""
		}
		return "http://" + host
	}
	proto := "http"
	if rawProto := r.Header.Get("X-Forwarded-Proto"); rawProto != "" {
		first, _, _ := strings.Cut(rawProto, ",")
		switch strings.ToLower(strings.TrimSpace(first)) {
		case "http":
			proto = "http"
		case "https":
			proto = "https"
		}
	}
	if rawHost := r.Header.Get("X-Forwarded-Host"); rawHost != "" {
		first, _, _ := strings.Cut(rawHost, ",")
		first = strings.TrimSpace(first)
		if isValidForwardedHost(first) {
			host = first
		}
	}
	if host == "" {
		return ""
	}
	return proto + "://" + host
}

// WWWAuthenticate 格式化用于 /mcp 端点的 Bearer WWW-Authenticate 质询响应头。
func WWWAuthenticate(origin, errCode string) string {
	hdr := fmt.Sprintf(`Bearer realm="mcp", resource_metadata="%s%s", scope="mcp"`, origin, MCPProtectedResourcePath)
	if errCode != "" {
		hdr += fmt.Sprintf(`, error="%s"`, errCode)
	}
	return hdr
}

// isLoopbackRemote 报告 remoteAddr 是否解析为回环 IP 地址。
func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isValidForwardedHost 校验 X-Forwarded-Host 不含控制字符或路径/userinfo 分隔符。
func isValidForwardedHost(h string) bool {
	if h == "" {
		return false
	}
	for i := 0; i < len(h); i++ {
		b := h[i]
		if b < 0x20 || b == 0x7f {
			return false
		}
		switch b {
		case ' ', '\t', '/', '\\', '@', '?', '#', '"':
			return false
		}
	}
	return true
}
