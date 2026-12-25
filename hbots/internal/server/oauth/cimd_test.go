package oauth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsAllowedCIMDIP(t *testing.T) {
	denied := []string{
		"127.0.0.1",
		"127.255.255.254",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"0.0.0.0",
		"0.1.2.3",
		"100.64.0.1",
		"100.127.255.254",
		"192.0.0.1",
		"192.0.2.1",
		"198.18.0.1",
		"198.51.100.1",
		"203.0.113.1",
		"224.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::",
		"::1",
		"fe80::1",
		"fe80::1%en0",
		"fc00::1",
		"fd12:3456:789a::1",
		"ff02::1",
		"::ffff:127.0.0.1",
		"::ffff:10.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:100.64.0.1",
		"::ffff:192.168.1.10",
		"64:ff9b::1",
		"64:ff9b:1::1",
		"100::1",
		"2001:db8::1",
		"2002::1",
		"fec0::1",
		"::0.0.0.1",
	}
	for _, s := range denied {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		if isAllowedCIMDIP(ip) {
			t.Errorf("isAllowedCIMDIP(%q) = true, want false", s)
		}
	}
	if isAllowedCIMDIP(netip.Addr{}) {
		t.Error("isAllowedCIMDIP(invalid) = true, want false")
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"::ffff:93.184.216.34",
		"2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, s := range allowed {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		if !isAllowedCIMDIP(ip) {
			t.Errorf("isAllowedCIMDIP(%q) = false, want true", s)
		}
	}
}

func TestCIMDSSRFRejectsLoopbackAndMixedDNS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SSRF guard should have blocked request before connecting")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := OpenClientStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	// Production default client rejects loopback httptest TLS server.
	if _, err := store.ResolveClient(context.Background(), srv.URL+"/client.json"); err == nil {
		t.Fatal("expected production ResolveClient to reject loopback TLS server")
	}

	// DNS returning both public and private IPs must be rejected without dialing.
	hc := newCIMDHTTPClient(isAllowedCIMDIP, func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("93.184.216.34"),
			netip.MustParseAddr("10.0.0.5"),
		}, nil
	}, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // test only
	store.cimdClient = hc
	if _, err := store.ResolveClient(context.Background(), "https://client.example.com/meta.json"); err == nil {
		t.Fatal("expected mixed public/private DNS result to be rejected")
	}
}

func TestCIMDURLValidationAndFallback(t *testing.T) {
	store, err := OpenClientStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	badURLs := []string{
		"https://example.com",
		"https://example.com/",
		"https://user:pass@example.com/client.json",
		"https://example.com/client.json#frag",
		"https://example.com/client.json#",
		"https://example.com/a/../client.json",
		"https://example.com/a/./client.json",
		"https://example.com/client.json ",
		"https://",
	}
	for _, u := range badURLs {
		if _, err := store.ResolveClient(context.Background(), u); err == nil {
			t.Errorf("ResolveClient(%q) expected error, got nil", u)
		}
	}

	// Non-https IDs fall back to DCR store.
	if _, err := store.ResolveClient(context.Background(), "http://example.com/client.json"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("http client_id err = %v, want ErrClientNotFound", err)
	}
	if err := store.CreateClient(Client{
		ClientID:                "hbots_dcr_1",
		ClientName:              "DCR",
		RedirectURIs:            []string{"https://example.com/cb"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        1,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ResolveClient(context.Background(), "hbots_dcr_1")
	if err != nil || got.ClientID != "hbots_dcr_1" {
		t.Fatalf("ResolveClient(dcr) = %+v, err=%v", got, err)
	}
}

func newTestCIMDStore(t *testing.T, srv *httptest.Server) *ClientStore {
	t.Helper()
	store, err := OpenClientStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tlsCfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	store.cimdClient = newCIMDHTTPClient(func(netip.Addr) bool { return true }, nil, tlsCfg)
	return store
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

	store := newTestCIMDStore(t, srv)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// Failures are rejected and never cached.
	for _, m := range []string{"redirect", "mismatch", "bad_redirect_uri", "empty_redirect_uri", "bad_auth_method", "oversized", "bad_ct", "bad_json"} {
		t.Run(m, func(t *testing.T) {
			mode.Store(m)
			id := srv.URL + "/" + m + ".json"
			if _, err := store.ResolveClient(context.Background(), id); err == nil {
				t.Fatalf("mode %s expected error, got nil", m)
			}
			if len(store.cimdCache) != 0 {
				t.Fatalf("mode %s should not cache failure", m)
			}
		})
	}

	// Success is normalized and cached across calls within TTL.
	hits.Store(0)
	mode.Store("ok")
	id := srv.URL + "/app.json"
	c1, err := store.ResolveClient(context.Background(), id)
	if err != nil {
		t.Fatalf("ResolveClient(ok) unexpected error: %v", err)
	}
	if c1.ClientID != id || c1.ClientName != "CIMD App" || c1.TokenEndpointAuthMethod != "none" {
		t.Fatalf("unexpected resolved client: %+v", c1)
	}
	// Mutating returned slice must not affect cached value.
	c1.RedirectURIs[0] = "https://evil.example.com/cb"
	c2, err := store.ResolveClient(context.Background(), id)
	if err != nil {
		t.Fatalf("cached ResolveClient unexpected error: %v", err)
	}
	if c2.RedirectURIs[0] != "https://example.com/cb" {
		t.Fatalf("cache was mutated: %+v", c2.RedirectURIs)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 fetch due to cache hit, got %d", got)
	}

	// Advancing past TTL triggers refetch.
	now = now.Add(cimdCacheTTL)
	if _, err := store.ResolveClient(context.Background(), id); err != nil {
		t.Fatalf("refetch after TTL unexpected error: %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 fetches after TTL expiry, got %d", got)
	}

	// Cache evicts oldest entry when exceeding 128 entries.
	for i := range maxCIMDCacheEntries + 2 {
		store.putCIMDCache(Client{ClientID: fmt.Sprintf("https://example.com/c/%d", i), RedirectURIs: []string{"https://example.com/cb"}})
	}
	if len(store.cimdCache) != maxCIMDCacheEntries {
		t.Fatalf("cache size = %d, want %d", len(store.cimdCache), maxCIMDCacheEntries)
	}
	if _, ok := store.getCIMDCache("https://example.com/c/0"); ok {
		t.Fatal("expected oldest entry c/0 to be evicted")
	}
	if _, ok := store.getCIMDCache("https://example.com/c/1"); ok {
		t.Fatal("expected second oldest entry c/1 to be evicted")
	}
	if _, ok := store.getCIMDCache(fmt.Sprintf("https://example.com/c/%d", maxCIMDCacheEntries+1)); !ok {
		t.Fatal("expected newest entry to remain cached")
	}
}

func TestCIMDGrantAndResponseTypes(t *testing.T) {
	var payload atomic.Value
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := payload.Load().(string)
		_, _ = fmt.Fprintf(w, body, srv.URL+r.URL.Path)
	}))
	defer srv.Close()

	store := newTestCIMDStore(t, srv)

	rejected := []struct {
		name string
		body string
	}{
		{"grant_types_empty", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"grant_types":[]}`},
		{"grant_types_client_credentials", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"grant_types":["client_credentials"]}`},
		{"grant_types_refresh_only", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"grant_types":["refresh_token"]}`},
		{"response_types_empty", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"response_types":[]}`},
		{"response_types_token", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"response_types":["token"]}`},
	}
	for _, tc := range rejected {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			payload.Store(tc.body)
			id := srv.URL + "/" + tc.name + ".json"
			if _, err := store.ResolveClient(context.Background(), id); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if len(store.cimdCache) != 0 {
				t.Fatalf("rejected CIMD doc %s must not be cached", tc.name)
			}
		})
	}

	accepted := []struct {
		name string
		body string
	}{
		{"both_omitted", `{"client_id":%q,"redirect_uris":["https://example.com/cb"]}`},
		{"exact_defaults", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"grant_types":["authorization_code"],"response_types":["code"]}`},
		{"superset_values", `{"client_id":%q,"redirect_uris":["https://example.com/cb"],"grant_types":["authorization_code","refresh_token"],"response_types":["code","id_token"]}`},
	}
	for _, tc := range accepted {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			payload.Store(tc.body)
			id := srv.URL + "/" + tc.name + ".json"
			c, err := store.ResolveClient(context.Background(), id)
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
			if c.ClientID != id {
				t.Fatalf("client_id = %q, want %q", c.ClientID, id)
			}
		})
	}
}
