package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// Request 表示插件侧的受控出站 HTTPS 请求模型。
type Request struct {
	Method        string
	URL           string
	URLTemplate   *contract.SecretTemplate
	Query         url.Values
	SecretQuery   map[string]contract.SecretTemplate
	Header        http.Header
	SecretHeaders map[string]contract.SecretTemplate
	Body          []byte
	BodyTemplate  *contract.SecretTemplate
}

// Response 表示插件侧的受控出站 HTTPS 响应模型。
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// Provider 执行受控出站 HTTPS 请求。
type Provider interface {
	Do(ctx context.Context, req Request) (*Response, error)
}

// plugin 实现注册 http.request 步骤的 [contract.Plugin]。
type plugin struct{ provider Provider }

// New 将 [Provider] 适配为执行受控出站 HTTPS 请求的 [contract.Plugin]。
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

// Name 返回插件名称。
func (p *plugin) Name() string { return "httpclient" }

// Register 向宿主注册 http.request 步骤。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("httpclient provider is required")
	}
	r.RegisterStep(step{provider: p.provider})
	return nil
}

// step 实现 http.request 步骤执行器。
type step struct{ provider Provider }

// Type 返回步骤类型名。
func (step) Type() string { return "http.request" }

// Capabilities 声明 http.request 为可写且支持双模式的步骤。
func (step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{Modes: contract.StepBoth}
}

// Execute 解析步骤配置并发起受控出站 HTTPS 请求。
func (s step) Execute(ctx context.Context, spec contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	req, err := requestFrom(spec.Config)
	if err != nil {
		return nil, err
	}
	resp, err := s.provider.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": resp.StatusCode, "body": string(resp.Body)}, nil
}

// requestFrom 从步骤配置构造出站 HTTPS 请求模型。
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

// refTemplate 将单个密钥引用包装为单占位符模板。
func refTemplate(ref contract.SecretRef) contract.SecretTemplate {
	return contract.SecretTemplate{Template: "{}", Refs: []contract.SecretRef{ref}}
}

// validateTemplate 校验模板占位符数量与密钥引用列表一致且键名非空。
func validateTemplate(t contract.SecretTemplate) error {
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

// asTemplate 尝试将任意配置值识别并解析为密钥模板。
func asTemplate(v any) (contract.SecretTemplate, bool, error) {
	switch val := v.(type) {
	case contract.SecretTemplate:
		return val, true, validateTemplate(val)
	case contract.SecretRef:
		if strings.TrimSpace(val.Key) == "" {
			return contract.SecretTemplate{}, true, fmt.Errorf("secret marker missing key")
		}
		return refTemplate(val), true, nil
	case map[string]any:
		if raw, ok := val[contract.SecretMarkerKey]; ok && len(val) == 1 {
			ref, err := parseRef(raw)
			if err != nil {
				return contract.SecretTemplate{}, true, err
			}
			return refTemplate(ref), true, nil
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

// parseRef 从配置载荷中解析单个 [contract.SecretRef]。
func parseRef(raw any) (contract.SecretRef, error) {
	if val, ok := raw.(contract.SecretRef); ok {
		if strings.TrimSpace(val.Key) == "" {
			return contract.SecretRef{}, fmt.Errorf("secret marker missing key")
		}
		return val, nil
	}
	m, _ := raw.(map[string]any)
	ns, _ := m["ns"].(string)
	key, _ := m["key"].(string)
	if strings.TrimSpace(key) == "" {
		return contract.SecretRef{}, fmt.Errorf("secret marker missing key")
	}
	return contract.SecretRef{Namespace: ns, Key: key}, nil
}

// parseTpl 从配置载荷中解析 [contract.SecretTemplate]。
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

// asSecretMap 将配置映射解析为仅包含密钥句柄的值映射。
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

// asQuery 将配置映射转换为 URL 查询参数。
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

// containsSecretHandle 递归检测结构化值中是否嵌套了密钥句柄。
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

// asHeader 将配置映射转换为 HTTP 请求头。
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
