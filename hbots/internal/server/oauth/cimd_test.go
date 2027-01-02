package oauth_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbots/auth"

	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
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

func TestCIMDResolveRejectsLoopback(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SSRF guard should have blocked request before connecting")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	authSvc, _ := newTestAuthService(t)
	resolver := oauth.NewClientResolver(authSvc)

	if _, err := resolver.Resolve(context.Background(), srv.URL+"/client.json"); err == nil {
		t.Fatal("expected production Resolve to reject loopback TLS server")
	}
}

func TestCIMDURLValidationAndFallback(t *testing.T) {
	authSvc, _ := newTestAuthService(t)
	resolver := oauth.NewClientResolver(authSvc)

	badURLs := []string{
		"https://example.com", "https://example.com/", "https://user:pass@example.com/client.json",
		"https://example.com/client.json#frag", "https://example.com/client.json#",
		"https://example.com/a/../client.json", "https://example.com/a/./client.json",
		"https://example.com/client.json ", "https://",
	}
	for _, u := range badURLs {
		if _, err := resolver.Resolve(context.Background(), u); err == nil {
			t.Errorf("Resolve(%q) expected error, got nil", u)
		}
	}

	if _, err := resolver.Resolve(context.Background(), "http://example.com/client.json"); !errors.Is(err, auth.ErrOAuthClientNotFound) {
		t.Fatalf("http client_id err = %v, want ErrOAuthClientNotFound", err)
	}
	created, err := authSvc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:   "DCR",
		RedirectURIs: []string{"https://example.com/cb"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolver.Resolve(context.Background(), created.ClientID)
	if err != nil || got.ClientID != created.ClientID {
		t.Fatalf("Resolve(dcr) = %+v, err=%v", got, err)
	}
}
