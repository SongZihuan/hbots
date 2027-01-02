package httpclient

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/httpclient/internal/plugin"
	"github.com/SongZihuan/hbots/httpclient/internal/service"
)

// Service 表示受控出站 HTTPS 服务。
type Service = service.Service

// Config 配置受控出站 HTTPS 服务。
type Config = service.Config

// NewService 构造受控出站 HTTPS 服务。
func NewService(cfg Config, secrets service.SecretResolver) (*Service, error) {
	return service.New(cfg, secrets)
}

// NewPlugin 通过 plugin.Provider 接口将 svc 适配为 [contract.Plugin]。
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

// providerAdapter 将 *service.Service 适配为 plugin.Provider。
type providerAdapter struct{ svc *service.Service }

// Do 将插件请求转换为服务请求并执行受控出站 HTTPS 调用。
func (a providerAdapter) Do(ctx context.Context, req plugin.Request) (*plugin.Response, error) {
	resp, err := a.svc.Do(ctx, service.Request{
		Method:        req.Method,
		URL:           req.URL,
		URLTemplate:   toServiceTemplatePtr(req.URLTemplate),
		Query:         req.Query,
		SecretQuery:   toServiceTemplateMap(req.SecretQuery),
		Header:        req.Header,
		SecretHeaders: toServiceTemplateMap(req.SecretHeaders),
		Body:          req.Body,
		BodyTemplate:  toServiceTemplatePtr(req.BodyTemplate),
	})
	if err != nil {
		return nil, err
	}
	return &plugin.Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: resp.Body}, nil
}

// toServiceTemplatePtr 将可选的契约密钥模板转换为服务层指针。
func toServiceTemplatePtr(t *contract.SecretTemplate) *service.SecretTemplate {
	if t == nil {
		return nil
	}
	out := toServiceTemplate(*t)
	return &out
}

// toServiceTemplateMap 批量转换契约密钥模板映射为服务层映射。
func toServiceTemplateMap(in map[string]contract.SecretTemplate) map[string]service.SecretTemplate {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]service.SecretTemplate, len(in))
	for k, v := range in {
		out[k] = toServiceTemplate(v)
	}
	return out
}

// toServiceTemplate 将单个契约密钥模板转换为服务层密钥模板。
func toServiceTemplate(t contract.SecretTemplate) service.SecretTemplate {
	refs := make([]service.SecretRef, len(t.Refs))
	for i, r := range t.Refs {
		refs[i] = service.SecretRef{Namespace: r.Namespace, Key: r.Key}
	}
	return service.SecretTemplate{Template: t.Template, Refs: refs}
}
