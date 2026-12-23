package service

import (
	"fmt"
	"net"
	stdhttp "net/http"
	"net/url"
	"path"
	"strings"
)

func (c *Service) guard(refs map[string]SecretRef, target *url.URL) error {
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

func (c *Service) checkRedirect(refs map[string]SecretRef, disable bool) func(*stdhttp.Request, []*stdhttp.Request) error {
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
