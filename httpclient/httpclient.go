// Package httpclient provides the entry facade for the controlled outbound HTTPS
// service and its decoupled BotGate plugin adapter.
package httpclient

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/httpclient/internal/plugin"
	"github.com/SongZihuan/hbots/httpclient/internal/service"
)

// Service is the controlled outbound HTTPS service.
type Service = service.Service

// Config configures the controlled outbound HTTPS service.
type Config = service.Config

// SecretRule binds a secret name to allowed HTTPS hosts and path prefixes.
type SecretRule = service.SecretRule

// NewService constructs the controlled outbound HTTPS service.
func NewService(cfg Config, secrets service.SecretResolver) (*Service, error) {
	return service.New(cfg, secrets)
}

// NewPlugin adapts svc as a contract.Plugin via the plugin.Provider interface.
func NewPlugin(svc *Service) contract.Plugin {
	if svc == nil {
		return plugin.New(nil)
	}
	return plugin.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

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

func toServiceTemplatePtr(t *contract.SecretTemplate) *service.SecretTemplate {
	if t == nil {
		return nil
	}
	out := toServiceTemplate(*t)
	return &out
}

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

func toServiceTemplate(t contract.SecretTemplate) service.SecretTemplate {
	refs := make([]service.SecretRef, len(t.Refs))
	for i, r := range t.Refs {
		refs[i] = service.SecretRef{Namespace: r.Namespace, Key: r.Key}
	}
	return service.SecretTemplate{Template: t.Template, Refs: refs}
}
