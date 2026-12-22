package httpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

type plugin struct{ svc *Service }

// NewPlugin adapts Service as a contract.Plugin that executes controlled HTTPS requests.
func NewPlugin(svc *Service) contract.Plugin { return &plugin{svc: svc} }
func (p *plugin) Name() string               { return "httpclient" }

func (p *plugin) Register(r contract.Registrar) error {
	if p.svc == nil {
		return fmt.Errorf("httpclient service is required")
	}
	r.RegisterStep(step{svc: p.svc})
	return nil
}

type step struct{ svc *Service }

func (step) Type() string { return "http.request" }
func (step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{Modes: contract.StepBoth}
}

func (s step) Execute(ctx context.Context, spec contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	req, err := requestFrom(spec.Config)
	if err != nil {
		return nil, err
	}
	resp, err := s.svc.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": resp.StatusCode, "body": string(resp.Body)}, nil
}

func requestFrom(cfg map[string]any) (Request, error) {
	if cfg == nil {
		cfg = map[string]any{}
	}
	method, _ := cfg["method"].(string)
	if method == "" {
		method = http.MethodGet
	}
	req := Request{Method: method, Query: asQuery(cfg["query"]), Header: asHeader(cfg["headers"])}
	if raw := cfg["url"]; raw != nil {
		if tpl, ok, err := asTemplate(raw); err != nil {
			return Request{}, err
		} else if ok {
			req.URLTemplate = &tpl
		} else {
			req.URL, _ = raw.(string)
		}
	}
	var err error
	if req.SecretQuery, err = asSecretMap(cfg["secret_query"]); err != nil {
		return Request{}, err
	}
	if req.SecretHeaders, err = asSecretMap(cfg["secret_headers"]); err != nil {
		return Request{}, err
	}
	if raw := cfg["body"]; raw != nil {
		if tpl, ok, err := asTemplate(raw); err != nil {
			return Request{}, err
		} else if ok {
			req.BodyTemplate = &tpl
		} else if s, ok := raw.(string); ok {
			req.Body = []byte(s)
		} else {
			if containsSecretHandle(raw) {
				return Request{}, fmt.Errorf("structured body cannot contain nested secret handles")
			}
			body, err := json.Marshal(raw)
			if err != nil {
				return Request{}, err
			}
			req.Body = body
		}
	}
	return req, nil
}

func asTemplate(v any) (contract.SecretTemplate, bool, error) {
	switch val := v.(type) {
	case contract.SecretTemplate:
		return val, true, validateTemplate(val)
	case contract.SecretRef:
		return RefTemplate(val), true, nil
	case map[string]any:
		if raw, ok := val[contract.SecretMarkerKey]; ok && len(val) == 1 {
			ref, err := parseRef(raw)
			return RefTemplate(ref), true, err
		}
		raw, hasTpl := val[contract.SecretTplMarkerKey]
		if !hasTpl {
			raw, hasTpl = val["template"], val["template"] != nil
			if hasTpl {
				raw = val
			}
		}
		if hasTpl {
			tpl, err := parseTpl(raw)
			return tpl, true, err
		}
	}
	return contract.SecretTemplate{}, false, nil
}

func parseRef(raw any) (contract.SecretRef, error) {
	if ref, ok := raw.(contract.SecretRef); ok {
		return ref, nil
	}
	m, _ := raw.(map[string]any)
	ns, _ := m["ns"].(string)
	key, _ := m["key"].(string)
	if strings.TrimSpace(key) == "" {
		return contract.SecretRef{}, fmt.Errorf("secret marker missing key")
	}
	return contract.SecretRef{Namespace: ns, Key: key}, nil
}

func parseTpl(raw any) (contract.SecretTemplate, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return contract.SecretTemplate{}, fmt.Errorf("invalid secret template marker")
	}
	tpl, _ := m["template"].(string)
	var refs []contract.SecretRef
	if items, ok := m["refs"].([]any); ok {
		for _, item := range items {
			ref, err := parseRef(item)
			if err != nil {
				return contract.SecretTemplate{}, err
			}
			refs = append(refs, ref)
		}
	}
	out := contract.SecretTemplate{Template: tpl, Refs: refs}
	return out, validateTemplate(out)
}

func asSecretMap(v any) (map[string]contract.SecretTemplate, error) {
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return nil, nil
	}
	out := make(map[string]contract.SecretTemplate, len(m))
	for key, raw := range m {
		tpl, ok, err := asTemplate(raw)
		if err != nil || !ok {
			if err == nil {
				err = fmt.Errorf("secret field %q must be a secret handle", key)
			}
			return nil, err
		}
		out[key] = tpl
	}
	return out, nil
}

func asQuery(v any) url.Values {
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return nil
	}
	out := make(url.Values, len(m))
	for key, raw := range m {
		out.Set(key, fmt.Sprint(raw))
	}
	return out
}

func containsSecretHandle(v any) bool {
	switch val := v.(type) {
	case contract.SecretRef, contract.SecretTemplate:
		return true
	case map[string]any:
		if _, ok := val[contract.SecretMarkerKey]; ok {
			return true
		}
		if _, ok := val[contract.SecretTplMarkerKey]; ok {
			return true
		}
		for _, item := range val {
			if containsSecretHandle(item) {
				return true
			}
		}
	case []any:
		for _, item := range val {
			if containsSecretHandle(item) {
				return true
			}
		}
	}
	return false
}

func asHeader(v any) http.Header {
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return nil
	}
	out := make(http.Header, len(m))
	for key, raw := range m {
		out.Set(key, fmt.Sprint(raw))
	}
	return out
}
