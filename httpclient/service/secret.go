package service

import (
	"context"
	"fmt"
	stdhttp "net/http"
	"net/url"
	"strings"
)

// SecretRef is an opaque handle referencing a secret in a SecretResolver namespace.
type SecretRef struct {
	Namespace string
	Key       string
}

// Redacted returns a safe display string for logs and scripts.
func (s SecretRef) Redacted() string {
	if s.Namespace != "" {
		return fmt.Sprintf("<secret:%s.%s>", s.Namespace, s.Key)
	}
	return fmt.Sprintf("<secret:%s>", s.Key)
}

// SecretTemplate fills `{}` placeholders with SecretRefs.
type SecretTemplate struct {
	Template string
	Refs     []SecretRef
}

// Redacted returns the template with every secret placeholder redacted.
func (t SecretTemplate) Redacted() string {
	out := t.Template
	for _, ref := range t.Refs {
		out = strings.Replace(out, "{}", ref.Redacted(), 1)
	}
	return out
}

// SecretResolver resolves namespaced secret keys at last moment before outbound I/O.
type SecretResolver interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}

func canonicalName(ref SecretRef) string {
	if ref.Namespace != "" {
		return ref.Namespace + "." + ref.Key
	}
	return ref.Key
}

// RefTemplate wraps a single SecretRef as a one-placeholder SecretTemplate.
func RefTemplate(ref SecretRef) SecretTemplate {
	return SecretTemplate{Template: "{}", Refs: []SecretRef{ref}}
}

// ValidateTemplate verifies placeholder count matches refs and every ref has a non-empty key.
func ValidateTemplate(t SecretTemplate) error {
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

func collectRefs(in Request) (map[string]SecretRef, error) {
	refs := map[string]SecretRef{}
	add := func(tpl SecretTemplate) error {
		if err := ValidateTemplate(tpl); err != nil {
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

func (c *Service) release(ctx context.Context, refs map[string]SecretRef, released map[string]string) error {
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

func inject(in Request, rawURL string, urlTpl *SecretTemplate, released map[string]string) (string, stdhttp.Header, []byte, error) {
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

func applyQuery(raw string, query url.Values, secretQuery map[string]SecretTemplate, released map[string]string) (string, error) {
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

func renderURL(tpl SecretTemplate, released map[string]string) (string, error) {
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

func render(tpl SecretTemplate, released map[string]string, escape func(string) string) (string, error) {
	if err := ValidateTemplate(tpl); err != nil {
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
