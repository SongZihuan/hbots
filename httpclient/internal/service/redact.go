package service

import (
	"encoding/json"
	stdhttp "net/http"
	"net/url"
	"sort"
	"strings"
)

// redactedError 包装已脱敏的错误信息并保留原始底层错误链。
type redactedError struct {
	msg string
	err error
}

// Error 返回脱敏后的错误文本。
func (e *redactedError) Error() string { return e.msg }

// Unwrap 返回被包装的原始错误。
func (e *redactedError) Unwrap() error { return e.err }

// redact 将字符串中出现的已释放密钥及其多种编码形式替换为脱敏标记。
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

// secretForms 生成密钥明文的原文、URL 查询/路径转义与 JSON 转义候选集合。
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

// jsonEscape 返回字符串经 JSON 编码并去掉外层引号后的转义形式。
func jsonEscape(value string) string {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) < 2 {
		return value
	}
	return string(raw[1 : len(raw)-1])
}

// redactHeader 复制并脱敏 HTTP 响应头中的全部值。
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
