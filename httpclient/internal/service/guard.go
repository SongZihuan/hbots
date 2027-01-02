package service

import (
	"fmt"
	stdhttp "net/http"
	"net/url"
	"strings"
)

// guardPath 校验 URL 路径解码后不包含父目录穿越段。
func guardPath(target *url.URL) error {
	raw := strings.TrimSpace(target.EscapedPath())
	if raw == "" || raw[0] != '/' {
		raw = "/" + strings.TrimPrefix(raw, "/")
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return err
	}
	if strings.Contains("/"+decoded+"/", "/../") {
		return fmt.Errorf("path must not contain parent directory segments")
	}
	return nil
}

// checkRedirect 构造重定向检查回调，限制 HTTPS、同源、最大跳转次数与路径安全。
func checkRedirect(disable bool) func(*stdhttp.Request, []*stdhttp.Request) error {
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
		return guardPath(req.URL)
	}
}

// parseHTTPS 解析并校验目标地址必须为带主机名的 HTTPS URL。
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

// requestURL 从请求中提取原始 URL 或已校验的 URL 密钥模板。
func requestURL(in Request) (string, *SecretTemplate, error) {
	if strings.TrimSpace(in.URL) != "" && in.URLTemplate != nil {
		return "", nil, fmt.Errorf("url and url template cannot both be set")
	}
	if in.URLTemplate != nil {
		if err := ValidateTemplate(*in.URLTemplate); err != nil {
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

// rejectPlaceholderAuthority 禁止密钥占位符出现在 scheme、用户信息、主机名或端口中。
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

// sameOrigin 报告两个 URL 的协议、主机名与端口（默认 443）是否同源。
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
