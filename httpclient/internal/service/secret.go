package service

import (
	"context"
	"fmt"
	stdhttp "net/http"
	"net/url"
	"strings"
)

// SecretRef 表示指向 [SecretResolver] 命名空间中某个密钥的不透明句柄。
type SecretRef struct {
	Namespace string
	Key       string
}

// Redacted 返回适合写入日志与脚本的安全脱敏文本。
func (s SecretRef) Redacted() string {
	if s.Namespace != "" {
		return fmt.Sprintf("<secret:%s.%s>", s.Namespace, s.Key)
	}
	return fmt.Sprintf("<secret:%s>", s.Key)
}

// SecretTemplate 使用 [SecretRef] 切片按顺序填充模板中的 `{}` 占位符。
type SecretTemplate struct {
	Template string
	Refs     []SecretRef
}

// Redacted 返回已将全部密钥占位符脱敏后的模板文本。
func (t SecretTemplate) Redacted() string {
	out := t.Template
	for _, ref := range t.Refs {
		out = strings.Replace(out, "{}", ref.Redacted(), 1)
	}
	return out
}

// SecretResolver 在发起出站 I/O 前的最后时刻按命名空间和键名解析密钥。
type SecretResolver interface {
	Get(ctx context.Context, namespace, key string) (string, error)
}

// canonicalName 返回密钥引用的规范化名称（含命名空间前缀）。
func canonicalName(ref SecretRef) string {
	if ref.Namespace != "" {
		return ref.Namespace + "." + ref.Key
	}
	return ref.Key
}

// RefTemplate 将单个 [SecretRef] 包装为单占位符密钥模板。
func RefTemplate(ref SecretRef) SecretTemplate {
	return SecretTemplate{Template: "{}", Refs: []SecretRef{ref}}
}

// ValidateTemplate 校验占位符数量与引用列表一致且每个引用键名非空。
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

// collectRefs 收集并校验请求中 URL、查询参数、请求头与请求体用到的全部密钥引用。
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

// release 通过密钥解析器释放全部引用并记录明文映射以供注入和脱敏。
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

// inject 将已释放的密钥明文注入最终 URL、查询参数、请求头与请求体。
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

// applyQuery 合并普通查询参数与密钥查询参数并追加到目标 URL。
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

// renderURL 渲染 URL 密钥模板，按位于路径还是查询串分别执行转义。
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

// render 使用可选转义函数渲染密钥模板中的全部占位符。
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
