package oauth

import (
	"encoding/json"
	"net/http"
)

const (
	// ProtectedResourcePath 是根级 RFC 9728 受保护资源元数据路径。
	ProtectedResourcePath = "/.well-known/oauth-protected-resource"
	// MCPProtectedResourcePath 是 /mcp 作用域下的 RFC 9728 元数据路径。
	MCPProtectedResourcePath = "/.well-known/oauth-protected-resource/mcp"
	// AuthServerMetadataPath 是 RFC 8414 授权服务器元数据路径。
	AuthServerMetadataPath = "/.well-known/oauth-authorization-server"
)

// ProtectedResourceMetadata 是 RFC 9728 元数据响应载荷。
type ProtectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// AuthorizationServerMetadata 是 RFC 8414 授权服务器元数据响应载荷。
type AuthorizationServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	ScopesSupported                   []string `json:"scopes_supported"`
	ClientIDMetadataDocumentSupported bool     `json:"client_id_metadata_document_supported"`
}

// RegisterMetadataRoutes 在 mux 上注册无鉴权的 RFC 9728 与 RFC 8414 元数据端点；
// 非 GET 请求返回 405 与 Allow: GET。
func RegisterMetadataRoutes(mux *http.ServeMux, publicURL string) {
	pr := protectedResourceHandler(publicURL)
	mux.Handle(ProtectedResourcePath, pr)
	mux.Handle(MCPProtectedResourcePath, pr)
	mux.Handle(AuthServerMetadataPath, authorizationServerHandler(publicURL))
}

// protectedResourceHandler 返回处理 RFC 9728 元数据请求的 HTTP 处理器。
func protectedResourceHandler(publicURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		origin := RequestOrigin(r, publicURL)
		writeJSON(w, ProtectedResourceMetadata{
			Resource:               origin + "/mcp",
			AuthorizationServers:   []string{origin},
			ScopesSupported:        []string{"mcp"},
			BearerMethodsSupported: []string{"header"},
		})
	})
}

// authorizationServerHandler 返回处理 RFC 8414 元数据请求的 HTTP 处理器。
func authorizationServerHandler(publicURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		origin := RequestOrigin(r, publicURL)
		writeJSON(w, AuthorizationServerMetadata{
			Issuer:                            origin,
			AuthorizationEndpoint:             origin + "/oauth/authorize",
			TokenEndpoint:                     origin + "/oauth/token",
			RegistrationEndpoint:              origin + "/oauth/register",
			RevocationEndpoint:                origin + "/oauth/revoke",
			ResponseTypesSupported:            []string{"code"},
			GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
			CodeChallengeMethodsSupported:     []string{"S256"},
			TokenEndpointAuthMethodsSupported: []string{"none"},
			ScopesSupported:                   []string{"mcp"},
			ClientIDMetadataDocumentSupported: true,
		})
	})
}

// writeJSON 以 HTTP 200 写出 JSON 响应体。
func writeJSON(w http.ResponseWriter, v any) { writeJSONStatus(w, http.StatusOK, v) }

// writeJSONStatus 以指定状态码写出 JSON 响应体。
func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
