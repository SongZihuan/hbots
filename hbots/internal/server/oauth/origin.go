// Package oauth provides request origin derivation, OAuth 2.1 metadata endpoints,
// and WWW-Authenticate challenge formatting for the /mcp endpoint.
package oauth

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// RequestOrigin derives the external origin (scheme://host[:port]) for r.
// A non-empty publicURL takes precedence. Forwarded headers are trusted only
// when r.RemoteAddr resolves to a loopback IP.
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

// WWWAuthenticate formats a Bearer WWW-Authenticate challenge header for /mcp.
func WWWAuthenticate(origin, errCode string) string {
	hdr := fmt.Sprintf(`Bearer realm="mcp", resource_metadata="%s%s", scope="mcp"`, origin, MCPProtectedResourcePath)
	if errCode != "" {
		hdr += fmt.Sprintf(`, error="%s"`, errCode)
	}
	return hdr
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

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
