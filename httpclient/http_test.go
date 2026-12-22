package httpclient_test

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/contract"
	httpclient "github.com/SongZihuan/hbots/httpclient"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (httpclient.Config{Timeout: -time.Second}).Validate(); err == nil {
		t.Fatal("expected negative timeout to fail Validate")
	}
	if err := (httpclient.Config{MaxResponseBytes: -1}).Validate(); err == nil {
		t.Fatal("expected negative max_response_bytes to fail Validate")
	}
	if err := (httpclient.Config{}).Validate(); err != nil {
		t.Fatalf("zero Config.Validate: %v", err)
	}
	if err := (httpclient.Config{Timeout: 30 * time.Second, MaxResponseBytes: 1 << 20}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
	if err := (httpclient.Config{Secrets: map[string]httpclient.SecretRule{
		"token": {Hosts: []string{"api.example.com"}, PathPrefixes: []string{"/v1/../admin"}},
	}}).Validate(); err == nil {
		t.Fatal("expected path prefix with .. to fail Validate")
	}
}

func TestSecretHandleHelpers(t *testing.T) {
	t.Parallel()

	ref := contract.SecretRef{Namespace: "vault", Key: "api_token"}
	if ref.Redacted() != "<secret:vault.api_token>" || canonicalName(ref) != "vault.api_token" {
		t.Fatalf("namespaced ref = %q %q", ref.Redacted(), canonicalName(ref))
	}
	plain := contract.SecretRef{Key: "api_token"}
	if plain.Redacted() != "<secret:api_token>" || canonicalName(plain) != "api_token" {
		t.Fatalf("plain ref = %q %q", plain.Redacted(), canonicalName(plain))
	}
	tpl := httpclient.RefTemplate(ref)
	if tpl.Redacted() != "<secret:vault.api_token>" {
		t.Fatalf("RefTemplate = %q", tpl.Redacted())
	}
}

func TestRejectPlainHTTPAndMissingHost(t *testing.T) {
	t.Parallel()

	client := newClient(t, httpclient.Config{}, nil)
	if _, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: "http://example.com/v1"}); err == nil {
		t.Fatal("expected plain HTTP to be rejected")
	} else if !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain HTTP error = %v", err)
	}
	if _, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: "https:///no-host"}); err == nil {
		t.Fatal("expected URL without host to be rejected")
	}
}

func TestHTTPSAllowAndSecretInjection(t *testing.T) {
	t.Parallel()

	const token = "super-secret-token"
	var sawAuth atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		if r.URL.Path != "/v1/resource" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	resolver := &mapResolver{values: map[string]string{"api_token": token}, calls: &atomic.Int32{}}
	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}, PathPrefixes: []string{"/v1"}},
		},
	}, resolver)

	resp, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/v1/resource",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "ok" {
		t.Fatalf("response = %d %q", resp.StatusCode, resp.Body)
	}
	if got, _ := sawAuth.Load().(string); got != token {
		t.Fatalf("Authorization = %q, want injected secret", got)
	}
	if resolver.calls.Load() != 1 {
		t.Fatalf("resolver calls = %d, want 1", resolver.calls.Load())
	}
}

func TestWhitelistHostAndPath(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	resolver := &mapResolver{values: map[string]string{"api_token": "tok"}, calls: &atomic.Int32{}}
	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{strings.ToUpper(hostOf(srv))}, PathPrefixes: []string{"/v1"}},
		},
	}, resolver)

	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/v1/ok",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	}); err != nil {
		t.Fatalf("allowed host/path: %v", err)
	}

	resolver.calls.Store(0)
	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/admin",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	}); err == nil {
		t.Fatal("expected path outside prefix to be rejected")
	}
	if resolver.calls.Load() != 0 {
		t.Fatal("secret must not be released before whitelist checks pass")
	}

	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(other.Close)
	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           other.URL + "/v1/ok",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	}); err == nil {
		t.Fatal("expected host outside whitelist to be rejected")
	}
	if resolver.calls.Load() != 0 {
		t.Fatal("secret must not be released for a disallowed host")
	}

	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/v1/../admin",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	}); err == nil {
		t.Fatal("expected .. path traversal to be rejected")
	}
}

func TestSameHostRedirectAllowedCrossHostBlocked(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/from", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/to", http.StatusFound)
	})
	mux.HandleFunc("/to", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "landed")
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{}, nil)
	resp, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: srv.URL + "/from"})
	if err != nil {
		t.Fatalf("same-host HTTPS redirect: %v", err)
	}
	if string(resp.Body) != "landed" {
		t.Fatalf("body = %q", resp.Body)
	}

	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "leaked")
	}))
	t.Cleanup(other.Close)

	cross := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(cross.Close)

	crossClient := newTLSClient(t, cross, httpclient.Config{}, nil)
	if _, err := crossClient.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: cross.URL + "/jump"}); err == nil {
		t.Fatal("expected cross-host redirect to be blocked")
	} else if !strings.Contains(err.Error(), "different host") {
		t.Fatalf("cross-host error = %v", err)
	}
}

func TestRedactSecretInErrorAndBody(t *testing.T) {
	t.Parallel()

	const token = "plain-secret-value"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "echo:"+r.Header.Get("Authorization")+":"+r.URL.Query().Get("access_token"))
	}))
	t.Cleanup(srv.Close)

	resolver := &mapResolver{values: map[string]string{"api_token": token}}
	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}},
		},
	}, resolver)

	resp, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/v1",
		SecretQuery:   map[string]contract.SecretTemplate{"access_token": secretTpl("api_token")},
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if strings.Contains(string(resp.Body), token) {
		t.Fatalf("response body leaked secret: %q", resp.Body)
	}
	if !strings.Contains(string(resp.Body), "<redacted:api_token>") {
		t.Fatalf("response body missing redaction: %q", resp.Body)
	}

	failClient := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}},
		},
	}, resolver)
	failClient.Transport = errTransport{msg: "dial failed for token " + token}
	_, err = failClient.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/v1",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked secret: %v", err)
	}
	if !strings.Contains(err.Error(), "<redacted:api_token>") {
		t.Fatalf("error missing redaction: %v", err)
	}

	failClient.Transport = errTransport{err: context.Canceled}
	_, err = failClient.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           srv.URL + "/v1",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected wrapped cancellation, got %v", err)
	}
}

func TestIPv6BracketHostAllowed(t *testing.T) {
	t.Parallel()

	client := newClient(t, httpclient.Config{
		Timeout: time.Second,
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{"[::1]"}},
		},
	}, &mapResolver{values: map[string]string{"api_token": "tok"}})
	_, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           "https://[::1]/v1",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	})
	if err == nil {
		t.Fatal("expected loopback IPv6 address to be blocked")
	}
	if strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("bracketed IPv6 host should match whitelist: %v", err)
	}
	if !strings.Contains(err.Error(), "blocked non-public address") {
		t.Fatalf("expected SSRF guard to block [::1], got %v", err)
	}
}

func TestURLSecretEscapedAndGzipRedacted(t *testing.T) {
	t.Parallel()

	const token = "a&b=c"
	var sawQuery atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawQuery.Store(r.URL.Query().Get("access_token"))
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte("echo:" + token + strings.Repeat("x", 32)))
		_ = gz.Close()
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{
		MaxResponseBytes: 16,
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}},
		},
	}, &mapResolver{values: map[string]string{"api_token": token}})

	_, err := client.Do(context.Background(), httpclient.Request{
		Method:      http.MethodGet,
		URL:         srv.URL + "/v1",
		SecretQuery: map[string]contract.SecretTemplate{"access_token": secretTpl("api_token")},
		Header:      http.Header{"Accept-Encoding": []string{"gzip"}},
	})
	if err == nil {
		t.Fatal("expected decompressed body to exceed max_response_bytes")
	}
	if got, _ := sawQuery.Load().(string); got != token {
		t.Fatalf("query token = %q, want escaped secret preserved", got)
	}
}

func TestEncodedURLSecretRedactedInError(t *testing.T) {
	t.Parallel()

	const token = "a&b=c"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}},
		},
	}, &mapResolver{values: map[string]string{"api_token": token}})
	client.Transport = errTransport{msg: "request failed for " + srv.URL + "/v1?access_token=" + url.QueryEscape(token)}
	_, err := client.Do(context.Background(), httpclient.Request{
		Method:      http.MethodGet,
		URL:         srv.URL + "/v1",
		SecretQuery: map[string]contract.SecretTemplate{"access_token": secretTpl("api_token")},
	})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), url.QueryEscape(token)) {
		t.Fatalf("error leaked encoded secret: %v", err)
	}
	if !strings.Contains(err.Error(), "<redacted:api_token>") {
		t.Fatalf("error missing redaction: %v", err)
	}
}

func TestRedirectLoopCapped(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{Timeout: 2 * time.Second}, nil)
	_, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: srv.URL + "/loop"})
	if err == nil {
		t.Fatal("expected redirect loop to stop")
	}
	if !strings.Contains(err.Error(), "10 redirects") {
		t.Fatalf("redirect loop error = %v", err)
	}
}

func TestNilSecretResolverReturnsError(t *testing.T) {
	t.Parallel()

	client := newClient(t, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{"api.example.com"}, PathPrefixes: []string{"/v1"}},
		},
	}, nil)
	_, err := client.Do(context.Background(), httpclient.Request{
		Method:        http.MethodGet,
		URL:           "https://api.example.com/v1/resource",
		SecretHeaders: map[string]contract.SecretTemplate{"Authorization": secretTpl("api_token")},
	})
	if err == nil {
		t.Fatal("expected nil secret resolver to return an error")
	}
	if !strings.Contains(err.Error(), "secret resolver is required") {
		t.Fatalf("nil resolver error = %v", err)
	}
}

func TestInjectedURLRechecksPathGuard(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "should-not-reach")
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}, PathPrefixes: []string{"/v1"}},
		},
	}, &mapResolver{values: map[string]string{"api_token": "../outside"}})

	tpl := contract.SecretTemplate{Template: srv.URL + "/v1/{}", Refs: []contract.SecretRef{{Key: "api_token"}}}
	_, err := client.Do(context.Background(), httpclient.Request{
		Method:      http.MethodGet,
		URLTemplate: &tpl,
	})
	if err == nil {
		t.Fatal("expected injected path to fail the destination guard")
	}
	if !strings.Contains(err.Error(), "parent directory") && !strings.Contains(err.Error(), "not allowed for path") {
		t.Fatalf("injected path error = %v", err)
	}
}

func TestResponseHeaderQueryTimeoutAndDisableRedirects(t *testing.T) {
	t.Parallel()

	const token = "a&b=c"
	var sawQuery atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/resource", func(w http.ResponseWriter, r *http.Request) {
		sawQuery.Store(r.URL.Query().Get("access_token") + "|" + r.URL.Query().Get("q"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"abc"`)
		w.Header().Add("X-RateLimit-Remaining", "9")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("/from", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/to", http.StatusFound)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, "late")
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{
		Timeout: time.Second,
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}, PathPrefixes: []string{"/v1"}},
		},
	}, &mapResolver{values: map[string]string{"api_token": token}})

	resp, err := client.Do(context.Background(), httpclient.Request{
		Method:      http.MethodGet,
		URL:         srv.URL + "/v1/resource?keep=1",
		Query:       url.Values{"q": []string{"hello world"}},
		SecretQuery: map[string]contract.SecretTemplate{"access_token": secretTpl("api_token")},
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("ETag") != `"abc"` || resp.Header.Get("X-RateLimit-Remaining") != "9" {
		t.Fatalf("response headers = %v", resp.Header)
	}
	if got, _ := sawQuery.Load().(string); got != token+"|hello world" {
		t.Fatalf("query = %q", got)
	}

	redirected, err := client.Do(context.Background(), httpclient.Request{
		Method:           http.MethodGet,
		URL:              srv.URL + "/from",
		DisableRedirects: true,
	})
	if err != nil {
		t.Fatalf("DisableRedirects: %v", err)
	}
	if redirected.StatusCode != http.StatusFound || redirected.Header.Get("Location") != "/to" {
		t.Fatalf("disabled redirect response = %d %v", redirected.StatusCode, redirected.Header)
	}

	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:  http.MethodGet,
		URL:     srv.URL + "/slow",
		Timeout: 20 * time.Millisecond,
	}); err == nil {
		t.Fatal("expected per-request timeout to fail")
	}
}

func TestSSRFBlocksNonPublicAddresses(t *testing.T) {
	t.Parallel()

	client := newClient(t, httpclient.Config{Timeout: time.Second}, nil)
	for _, raw := range []string{
		"https://127.0.0.1/",
		"https://localhost/",
		"https://[::1]/",
		"https://10.0.0.1/",
		"https://192.168.1.1/",
		"https://169.254.169.254/",
		"https://0.0.0.0/",
		"https://0.1.2.3/",
		"https://100.64.0.1/",
		"https://100.100.100.200/",
		"https://192.0.0.1/",
		"https://198.18.0.1/",
		"https://240.0.0.1/",
		"https://255.255.255.255/",
		"https://[64:ff9b::808:808]/",
		"https://224.0.0.1/",
	} {
		_, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: raw})
		if err == nil {
			t.Fatalf("%s: expected non-public address to be blocked", raw)
		}
		if !strings.Contains(err.Error(), "blocked non-public address") {
			t.Fatalf("%s: error = %v", raw, err)
		}
	}
}

func TestPathSecretUsesPathEscape(t *testing.T) {
	t.Parallel()

	const token = "a b"
	var sawPath atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath.Store(r.URL.EscapedPath() + "|" + r.URL.Path)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}, PathPrefixes: []string{"/v1"}},
		},
	}, &mapResolver{values: map[string]string{"api_token": token}})

	tpl := contract.SecretTemplate{Template: srv.URL + "/v1/{}", Refs: []contract.SecretRef{{Key: "api_token"}}}
	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:      http.MethodGet,
		URLTemplate: &tpl,
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got, _ := sawPath.Load().(string); got != "/v1/a%20b|/v1/a b" {
		t.Fatalf("path = %q, want PathEscape space", got)
	}
}

func TestJSONAndOverlappingSecretsRedacted(t *testing.T) {
	t.Parallel()

	const short = "tok"
	const long = `tok-"<secret>"`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"short":"tok","long":"tok-\"\u003csecret\u003e\""}`)
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"short": {Hosts: []string{hostOf(srv)}},
			"long":  {Hosts: []string{hostOf(srv)}},
		},
	}, &mapResolver{values: map[string]string{"short": short, "long": long}})

	resp, err := client.Do(context.Background(), httpclient.Request{
		Method: http.MethodGet,
		URL:    srv.URL + "/v1",
		SecretHeaders: map[string]contract.SecretTemplate{
			"X-Short": secretTpl("short"),
			"X-Long":  secretTpl("long"),
		},
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	body := string(resp.Body)
	if strings.Contains(body, short) || strings.Contains(body, long) || strings.Contains(body, `tok-\"\u003csecret\u003e\"`) || strings.Contains(body, "-\"<secret>\"") {
		t.Fatalf("response leaked secret forms: %q", body)
	}
	if !strings.Contains(body, "<redacted:short>") || !strings.Contains(body, "<redacted:long>") {
		t.Fatalf("response missing redaction: %q", body)
	}
}

func TestPlainFieldsAreNotScannedForSecrets(t *testing.T) {
	t.Parallel()

	var saw atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		saw.Store(r.URL.RawQuery + "|" + r.Header.Get("X-Note") + "|" + string(body))
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	resolver := &mapResolver{values: map[string]string{"api_token": "tok"}, calls: &atomic.Int32{}}
	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"api_token": {Hosts: []string{hostOf(srv)}},
		},
	}, resolver)

	if _, err := client.Do(context.Background(), httpclient.Request{
		Method: http.MethodPost,
		URL:    srv.URL + "/v1",
		Query:  url.Values{"access_token": []string{"{{secret:api_token}}"}},
		Header: http.Header{"X-Note": []string{"{{secret:api_token}}"}},
		Body:   []byte("{{secret:api_token}}"),
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resolver.calls.Load() != 0 {
		t.Fatal("plain fields must not trigger secret resolution")
	}
	if got, _ := saw.Load().(string); got != "access_token=%7B%7Bsecret%3Aapi_token%7D%7D|{{secret:api_token}}|{{secret:api_token}}" {
		t.Fatalf("plain fields were rewritten: %q", got)
	}
}

func TestNamespaceIsolationAndBodyTemplate(t *testing.T) {
	t.Parallel()

	var saw atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		saw.Store(r.Header.Get("Authorization") + "|" + string(body))
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	resolver := &mapResolver{values: map[string]string{"vault.api_token": "vault-secret", "runner.api_token": "runner-secret"}}
	client := newTLSClient(t, srv, httpclient.Config{
		Secrets: map[string]httpclient.SecretRule{
			"vault.api_token": {Hosts: []string{hostOf(srv)}},
		},
	}, resolver)

	bodyTpl := contract.SecretTemplate{Template: "token={}", Refs: []contract.SecretRef{{Namespace: "vault", Key: "api_token"}}}
	if _, err := client.Do(context.Background(), httpclient.Request{
		Method: http.MethodPost,
		URL:    srv.URL + "/v1",
		SecretHeaders: map[string]contract.SecretTemplate{
			"Authorization": httpclient.RefTemplate(contract.SecretRef{Namespace: "vault", Key: "api_token"}),
		},
		BodyTemplate: &bodyTpl,
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got, _ := saw.Load().(string); got != "vault-secret|token=vault-secret" {
		t.Fatalf("namespaced secret = %q", got)
	}

	if _, err := client.Do(context.Background(), httpclient.Request{
		Method: http.MethodGet,
		URL:    srv.URL + "/v1",
		SecretHeaders: map[string]contract.SecretTemplate{
			"Authorization": httpclient.RefTemplate(contract.SecretRef{Namespace: "runner", Key: "api_token"}),
		},
	}); err == nil {
		t.Fatal("expected runner namespace to miss the vault rule")
	}
}

func TestSecretTemplateValidation(t *testing.T) {
	t.Parallel()

	client := newClient(t, httpclient.Config{}, nil)
	tpl := contract.SecretTemplate{Template: "https://example.com/{}", Refs: nil}
	if _, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URLTemplate: &tpl}); err == nil {
		t.Fatal("expected placeholder/ref mismatch to fail")
	}
	hostTpl := contract.SecretTemplate{Template: "https://{}/v1", Refs: []contract.SecretRef{{Key: "api_token"}}}
	if _, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URLTemplate: &hostTpl}); err == nil {
		t.Fatal("expected host placeholder to fail")
	}
	if _, err := client.Do(context.Background(), httpclient.Request{
		Method:       http.MethodPost,
		URL:          "https://example.com/v1",
		Body:         []byte("plain"),
		BodyTemplate: &contract.SecretTemplate{Template: "{}", Refs: []contract.SecretRef{{Key: "api_token"}}},
	}); err == nil {
		t.Fatal("expected Body and BodyTemplate together to fail")
	}
}

func TestQueryMergePreservesOriginalRawQuery(t *testing.T) {
	t.Parallel()

	var saw atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw.Store(r.URL.RawQuery)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{}, nil)
	if _, err := client.Do(context.Background(), httpclient.Request{
		Method: http.MethodGet,
		URL:    srv.URL + "/v1?keep=1;flag=2&bad=%zz",
		Query:  url.Values{"q": []string{"ok"}},
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got, _ := saw.Load().(string); got != "keep=1;flag=2&bad=%zz&q=ok" {
		t.Fatalf("raw query = %q, want original pairs preserved", got)
	}
}

func TestMaxResponseBytes(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "abcdef")
	}))
	t.Cleanup(srv.Close)

	client := newTLSClient(t, srv, httpclient.Config{MaxResponseBytes: 4}, nil)
	if _, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, URL: srv.URL + "/"}); err == nil {
		t.Fatal("expected oversized response to fail")
	}
}

type mapResolver struct {
	values map[string]string
	err    error
	calls  *atomic.Int32
}

func (m *mapResolver) Get(_ context.Context, namespace, key string) (string, error) {
	if m.calls != nil {
		m.calls.Add(1)
	}
	key = canonicalName(contract.SecretRef{Namespace: namespace, Key: key})
	if m.err != nil {
		return m.values[key], m.err
	}
	value, ok := m.values[key]
	if !ok {
		return "", errString("missing " + key)
	}
	return value, nil
}

type errString string

func (e errString) Error() string { return string(e) }

type errTransport struct {
	msg string
	err error
}

func (e errTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if e.err != nil {
		return nil, e.err
	}
	return nil, errString(e.msg)
}

func canonicalName(ref contract.SecretRef) string {
	if ref.Namespace != "" {
		return ref.Namespace + "." + ref.Key
	}
	return ref.Key
}

func secretTpl(key string) contract.SecretTemplate {
	return httpclient.RefTemplate(contract.SecretRef{Key: key})
}

func newClient(t *testing.T, cfg httpclient.Config, secrets contract.ValueResolver) *httpclient.Service {
	t.Helper()
	client, err := httpclient.New(cfg, secrets)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func newTLSClient(t *testing.T, srv *httptest.Server, cfg httpclient.Config, secrets contract.ValueResolver) *httpclient.Service {
	t.Helper()
	client := newClient(t, cfg, secrets)
	client.Transport = srv.Client().Transport
	return client
}

func hostOf(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "https://")
}
