package oauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
)

func newTestAuthService(t *testing.T) (*auth.Service, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	svc, err := auth.NewService(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, dbPath
}

func TestCIMDSSRFRejectsLoopbackAndMixedDNS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SSRF guard should have blocked request before connecting")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	authSvc, _ := newTestAuthService(t)
	resolver := NewClientResolver(authSvc)

	if _, err := resolver.Resolve(context.Background(), srv.URL+"/client.json"); err == nil {
		t.Fatal("expected production Resolve to reject loopback TLS server")
	}

	resolver.httpClient = newCIMDHTTPClient(isAllowedCIMDIP, func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("93.184.216.34"),
			netip.MustParseAddr("10.0.0.5"),
		}, nil
	}, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // test only
	if _, err := resolver.Resolve(context.Background(), "https://client.example.com/meta.json"); err == nil {
		t.Fatal("expected mixed public/private DNS result to be rejected")
	}
}

func newTestCIMDResolver(t *testing.T, authSvc *auth.Service, srv *httptest.Server) *ClientResolver {
	t.Helper()
	resolver := NewClientResolver(authSvc)
	tlsCfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	resolver.httpClient = newCIMDHTTPClient(func(netip.Addr) bool { return true }, nil, tlsCfg)
	return resolver
}

func TestCIMDFetchValidationAndCache(t *testing.T) {
	var hits atomic.Int64
	var mode atomic.Value
	mode.Store("ok")

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch mode.Load().(string) {
		case "ok":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = fmt.Fprintf(w, `{"client_id":%q,"client_name":"  CIMD App  ","redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":""}`, srv.URL+r.URL.Path)
		case "redirect":
			http.Redirect(w, r, srv.URL+"/other.json", http.StatusFound)
		case "mismatch":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"client_id":"https://other.example.com/client.json","redirect_uris":["https://example.com/cb"]}`)
		case "bad_redirect_uri":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["http://example.com/cb"]}`, srv.URL+r.URL.Path)
		case "empty_redirect_uri":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":[]}`, srv.URL+r.URL.Path)
		case "bad_auth_method":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"client_secret_basic"}`, srv.URL+r.URL.Path)
		case "oversized":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"client_id":%q,"client_name":"%s","redirect_uris":["https://example.com/cb"]}`, srv.URL+r.URL.Path, strings.Repeat("x", 64<<10))
		case "bad_ct":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://example.com/cb"]}`, srv.URL+r.URL.Path)
		case "bad_json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `[]`)
		}
	}))
	defer srv.Close()

	authSvc, _ := newTestAuthService(t)
	resolver := newTestCIMDResolver(t, authSvc, srv)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	resolver.now = func() time.Time { return now }

	for _, m := range []string{"redirect", "mismatch", "bad_redirect_uri", "empty_redirect_uri", "bad_auth_method", "oversized", "bad_ct", "bad_json"} {
		t.Run(m, func(t *testing.T) {
			mode.Store(m)
			if _, err := resolver.Resolve(context.Background(), srv.URL+"/"+m+".json"); err == nil {
				t.Fatalf("mode %s expected error, got nil", m)
			}
			if len(resolver.cache) != 0 {
				t.Fatalf("mode %s should not cache failure", m)
			}
		})
	}

	hits.Store(0)
	mode.Store("ok")
	id := srv.URL + "/app.json"
	c1, err := resolver.Resolve(context.Background(), id)
	if err != nil {
		t.Fatalf("Resolve(ok) unexpected error: %v", err)
	}
	if c1.ClientID != id || c1.ClientName != "CIMD App" || c1.TokenEndpointAuthMethod != "none" {
		t.Fatalf("unexpected resolved client: %+v", c1)
	}
	c1.RedirectURIs[0] = "https://evil.example.com/cb"
	c2, err := resolver.Resolve(context.Background(), id)
	if err != nil {
		t.Fatalf("cached Resolve unexpected error: %v", err)
	}
	if c2.RedirectURIs[0] != "https://example.com/cb" {
		t.Fatalf("cache was mutated: %+v", c2.RedirectURIs)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 fetch due to cache hit, got %d", got)
	}

	now = now.Add(cimdCacheTTL)
	if _, err := resolver.Resolve(context.Background(), id); err != nil {
		t.Fatalf("refetch after TTL unexpected error: %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 fetches after TTL expiry, got %d", got)
	}

	for i := range maxCIMDCacheEntries + 2 {
		resolver.putCache(auth.OAuthClient{ClientID: fmt.Sprintf("https://example.com/c/%d", i), RedirectURIs: []string{"https://example.com/cb"}})
	}
	if len(resolver.cache) != maxCIMDCacheEntries {
		t.Fatalf("cache size = %d, want %d", len(resolver.cache), maxCIMDCacheEntries)
	}
	if _, ok := resolver.getCache("https://example.com/c/0"); ok {
		t.Fatal("expected oldest entry c/0 to be evicted")
	}
	if _, ok := resolver.getCache(fmt.Sprintf("https://example.com/c/%d", maxCIMDCacheEntries+1)); !ok {
		t.Fatal("expected newest entry to remain cached")
	}
}
