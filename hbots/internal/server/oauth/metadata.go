package oauth

import (
	"encoding/json"
	"net/http"
)

const (
	// ProtectedResourcePath is the root RFC 9728 metadata path.
	ProtectedResourcePath = "/.well-known/oauth-protected-resource"
	// MCPProtectedResourcePath is the /mcp-scoped RFC 9728 metadata path.
	MCPProtectedResourcePath = "/.well-known/oauth-protected-resource/mcp"
	// AuthServerMetadataPath is the RFC 8414 authorization server metadata path.
	AuthServerMetadataPath = "/.well-known/oauth-authorization-server"
)

// ProtectedResourceMetadata is the RFC 9728 response payload.
type ProtectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// AuthorizationServerMetadata is the RFC 8414 response payload.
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

// RegisterMetadataRoutes registers unauthenticated RFC 9728 and RFC 8414
// metadata endpoints on mux. Non-GET requests return 405 with Allow: GET.
func RegisterMetadataRoutes(mux *http.ServeMux, publicURL string) {
	pr := protectedResourceHandler(publicURL)
	mux.Handle(ProtectedResourcePath, pr)
	mux.Handle(MCPProtectedResourcePath, pr)
	mux.Handle(AuthServerMetadataPath, authorizationServerHandler(publicURL))
}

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

func writeJSON(w http.ResponseWriter, v any) { writeJSONStatus(w, http.StatusOK, v) }

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
