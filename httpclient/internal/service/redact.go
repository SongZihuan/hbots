package service

import (
	"encoding/json"
	stdhttp "net/http"
	"net/url"
	"sort"
	"strings"
)

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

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

func jsonEscape(value string) string {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) < 2 {
		return value
	}
	return string(raw[1 : len(raw)-1])
}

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
