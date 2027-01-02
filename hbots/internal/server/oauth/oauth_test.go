package oauth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

func TestRequestOrigin(t *testing.T) {
	tests := []struct {
		name      string
		publicURL string
		remote    string
		host      string
		xfProto   string
		xfHost    string
		want      string
	}{
		{
			name:      "public_url_precedence",
			publicURL: "https://example.com/",
			remote:    "127.0.0.1:54321",
			host:      "internal.local:8080",
			xfProto:   "http",
			xfHost:    "spoof.example.com",
			want:      "https://example.com",
		},
		{
			name:      "public_url_non_loopback_precedence",
			publicURL: "https://example.com:8443",
			remote:    "192.0.2.1:54321",
			host:      "internal.local:8080",
			xfProto:   "http",
			xfHost:    "spoof.example.com",
			want:      "https://example.com:8443",
		},
		{
			name:    "loopback_ipv4_trusts_forwarded",
			remote:  "127.0.0.1:54321",
			host:    "127.0.0.1:8080",
			xfProto: "https",
			xfHost:  "example.com:8443",
			want:    "https://example.com:8443",
		},
		{
			name:    "loopback_ipv4_alt_trusts_comma_lists",
			remote:  "127.0.0.2:1234",
			host:    "127.0.0.1:8080",
			xfProto: "HTTPS, http",
			xfHost:  "example.com, proxy.local",
			want:    "https://example.com",
		},
		{
			name:    "loopback_ipv6_trusts_forwarded",
			remote:  "[::1]:54321",
			host:    "[::1]:8080",
			xfProto: "https",
			xfHost:  "example.com",
			want:    "https://example.com",
		},
		{
			name:    "loopback_invalid_proto_falls_back_http",
			remote:  "127.0.0.1:54321",
			host:    "127.0.0.1:8080",
			xfProto: "javascript",
			xfHost:  "example.com",
			want:    "http://example.com",
		},
		{
			name:    "loopback_invalid_proto_ftp_falls_back_http",
			remote:  "127.0.0.1:54321",
			host:    "127.0.0.1:8080",
			xfProto: "ftp",
			want:    "http://127.0.0.1:8080",
		},
		{
			name:    "loopback_invalid_xfhost_slash",
			remote:  "127.0.0.1:54321",
			host:    "127.0.0.1:8080",
			xfProto: "https",
			xfHost:  "example.com/evil",
			want:    "https://127.0.0.1:8080",
		},
		{
			name:    "loopback_invalid_xfhost_space",
			remote:  "127.0.0.1:54321",
			host:    "127.0.0.1:8080",
			xfProto: "https",
			xfHost:  "bad host",
			want:    "https://127.0.0.1:8080",
		},
		{
			name:    "loopback_invalid_xfhost_at_and_quote",
			remote:  "127.0.0.1:54321",
			host:    "127.0.0.1:8080",
			xfProto: "https",
			xfHost:  `user@example.com`,
			want:    "https://127.0.0.1:8080",
		},
		{
			name:   "loopback_invalid_xfhost_quote",
			remote: "127.0.0.1:54321",
			host:   "127.0.0.1:8080",
			xfHost: `example.com"x`,
			want:   "http://127.0.0.1:8080",
		},
		{
			name:   "loopback_missing_forwarded_headers",
			remote: "127.0.0.1:54321",
			host:   "127.0.0.1:8080",
			want:   "http://127.0.0.1:8080",
		},
		{
			name:    "non_loopback_ignores_forwarded",
			remote:  "192.0.2.1:44321",
			host:    "example.com:8080",
			xfProto: "https",
			xfHost:  "evil.example.com",
			want:    "http://example.com:8080",
		},
		{
			name:    "unparseable_remote_ignores_forwarded",
			remote:  "not-an-addr",
			host:    "example.com:8080",
			xfProto: "https",
			xfHost:  "evil.example.com",
			want:    "http://example.com:8080",
		},
		{
			name:    "empty_remote_ignores_forwarded",
			remote:  "",
			host:    "example.com:8080",
			xfProto: "https",
			xfHost:  "evil.example.com",
			want:    "http://example.com:8080",
		},
		{
			name:   "empty_host_returns_empty",
			remote: "127.0.0.1:54321",
			host:   "",
			want:   "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
			r.Host = tc.host
			r.URL.Host = tc.host
			r.RemoteAddr = tc.remote
			if tc.xfProto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.xfProto)
			}
			if tc.xfHost != "" {
				r.Header.Set("X-Forwarded-Host", tc.xfHost)
			}
			if got := oauth.RequestOrigin(r, tc.publicURL); got != tc.want {
				t.Fatalf("RequestOrigin() = %q, want %q", got, tc.want)
			}
		})
	}
	if got := oauth.RequestOrigin(nil, ""); got != "" {
		t.Fatalf("RequestOrigin(nil, \"\") = %q, want \"\"", got)
	}
}

func TestProtectedResourceMetadataEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	oauth.RegisterMetadataRoutes(mux, "")

	for _, path := range []string{oauth.ProtectedResourcePath, oauth.MCPProtectedResourcePath} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Host = "127.0.0.1:8080"
			r.RemoteAddr = "127.0.0.1:54321"
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("X-Forwarded-Host", "example.com")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", ct)
			}
			var got oauth.ProtectedResourceMetadata
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			want := oauth.ProtectedResourceMetadata{
				Resource:               "https://example.com/mcp",
				AuthorizationServers:   []string{"https://example.com"},
				ScopesSupported:        []string{"mcp"},
				BearerMethodsSupported: []string{"header"},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
		})
	}
}

func TestAuthorizationServerMetadataEndpoint(t *testing.T) {
	mux := http.NewServeMux()
	oauth.RegisterMetadataRoutes(mux, "https://example.com")

	r := httptest.NewRequest(http.MethodGet, oauth.AuthServerMetadataPath, nil)
	r.Host = "internal.local:8080"
	r.RemoteAddr = "192.0.2.1:54321"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var got oauth.AuthorizationServerMetadata
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := oauth.AuthorizationServerMetadata{
		Issuer:                            "https://example.com",
		AuthorizationEndpoint:             "https://example.com/oauth/authorize",
		TokenEndpoint:                     "https://example.com/oauth/token",
		RegistrationEndpoint:              "https://example.com/oauth/register",
		RevocationEndpoint:                "https://example.com/oauth/revoke",
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		ScopesSupported:                   []string{"mcp"},
		ClientIDMetadataDocumentSupported: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestMetadataEndpointsRejectNonGET(t *testing.T) {
	mux := http.NewServeMux()
	oauth.RegisterMetadataRoutes(mux, "https://example.com")

	paths := []string{oauth.ProtectedResourcePath, oauth.MCPProtectedResourcePath, oauth.AuthServerMetadataPath}
	methods := []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead, http.MethodOptions}
	for _, path := range paths {
		for _, method := range methods {
			r := httptest.NewRequest(method, path, nil)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d, want 405", method, path, w.Code)
			}
			if allow := w.Header().Get("Allow"); allow != http.MethodGet {
				t.Fatalf("%s %s Allow = %q, want GET", method, path, allow)
			}
		}
	}
}
