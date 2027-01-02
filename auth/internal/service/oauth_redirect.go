package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// reverseSchemeRE 匹配反向域名格式的自定义 URI scheme。
var reverseSchemeRE = regexp.MustCompile(`^[a-z][a-z0-9+-]*(\.[a-z0-9+-]+)+$`)

// ValidateOAuthRedirectURIs 校验非空的 OAuth 重定向 URI 列表。
func ValidateOAuthRedirectURIs(uris []string) error {
	if len(uris) == 0 {
		return fmt.Errorf("%w: redirect_uris 不能为空", ErrOAuthInvalidRedirectURI)
	}
	for _, raw := range uris {
		if err := ValidateOAuthRedirectURI(raw); err != nil {
			return err
		}
	}
	return nil
}

// ValidateOAuthRedirectURI 校验单个 OAuth 2.1 重定向 URI。
func ValidateOAuthRedirectURI(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.Contains(raw, "#") || strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return fmt.Errorf("%w: 无效的 redirect_uri", ErrOAuthInvalidRedirectURI)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf("%w: 无效的 redirect_uri", ErrOAuthInvalidRedirectURI)
	}
	switch scheme := strings.ToLower(u.Scheme); scheme {
	case "https":
		if u.Host == "" || u.Hostname() == "" {
			return fmt.Errorf("%w: https redirect_uri 必须包含主机名", ErrOAuthInvalidRedirectURI)
		}
	case "http":
		if u.Host == "" || !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: 仅允许回环地址使用明文 http redirect_uri", ErrOAuthInvalidRedirectURI)
		}
	default:
		if !reverseSchemeRE.MatchString(scheme) || (u.Host == "" && u.Path == "") {
			return fmt.Errorf("%w: 不支持的 redirect_uri scheme", ErrOAuthInvalidRedirectURI)
		}
	}
	return nil
}

// MatchOAuthRedirectURI 检查精确匹配或 RFC 8252 回环 HTTP 动态端口匹配。
func MatchOAuthRedirectURI(registeredURIs []string, requested string) bool {
	if slices.Contains(registeredURIs, requested) {
		return true
	}
	if strings.Contains(requested, "#") {
		return false
	}
	reqU, err := url.Parse(requested)
	if err != nil || !isLoopbackHTTPRedirect(reqU) {
		return false
	}
	for _, reg := range registeredURIs {
		if strings.Contains(reg, "#") {
			continue
		}
		regU, err := url.Parse(reg)
		if err != nil || !isLoopbackHTTPRedirect(regU) {
			continue
		}
		if regU.Scheme == reqU.Scheme && regU.Hostname() == reqU.Hostname() &&
			regU.Path == reqU.Path && regU.RawPath == reqU.RawPath &&
			regU.RawQuery == reqU.RawQuery && regU.ForceQuery == reqU.ForceQuery {
			return true
		}
	}
	return false
}

// IsValidOAuthCodeChallenge 校验 43 位无填充 base64url 的 PKCE S256 质询串。
func IsValidOAuthCodeChallenge(s string) bool {
	if len(s) != 43 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < 'A' || b > 'Z') && (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

// IsReverseDomainScheme 报告 scheme 是否符合反向域名自定义协议格式。
func IsReverseDomainScheme(scheme string) bool {
	return reverseSchemeRE.MatchString(strings.ToLower(scheme))
}

// isLoopbackHost 报告主机名是否为本地回环地址。
func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// isLoopbackHTTPRedirect 报告 u 是否为合法的回环明文 HTTP 重定向 URI。
func isLoopbackHTTPRedirect(u *url.URL) bool {
	if u == nil || strings.ToLower(u.Scheme) != "http" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" && !isValidPort(port) {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

// isValidPort 校验十进制端口号是否处于 1..65535 范围内且无前导零。
func isValidPort(port string) bool {
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	n := 0
	for i := range len(port) {
		b := port[i]
		if b < '0' || b > '9' {
			return false
		}
		n = n*10 + int(b-'0')
	}
	return n >= 1 && n <= 65535
}

// isValidOAuthCodeVerifier 校验 PKCE code_verifier 的长度与字符集。
func isValidOAuthCodeVerifier(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		isAlphaNum := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '-' && b != '.' && b != '_' && b != '~' {
			return false
		}
	}
	return true
}

// verifyPKCES256 以常量时间校验 PKCE S256 的 verifier 与 challenge 是否匹配。
func verifyPKCES256(verifier, challenge string) bool {
	if !isValidOAuthCodeVerifier(verifier) || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

// isValidAccessTokenResource 校验访问令牌绑定的受众资源 URI 是否合法。
func isValidAccessTokenResource(resource, publicURL string) bool {
	if p := strings.TrimRight(strings.TrimSpace(publicURL), "/"); p != "" {
		return resource == p+"/mcp"
	}
	if resource == "" || strings.Contains(resource, "#") {
		return false
	}
	u, err := url.Parse(resource)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return u.Path == "/mcp" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.RawFragment == ""
}
