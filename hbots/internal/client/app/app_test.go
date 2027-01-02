package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
	clientcfg "github.com/SongZihuan/hbots/hbots/internal/client/config"
)

func TestValidateServerURL(t *testing.T) {
	if got, err := clientapp.ValidateServerURL("http://127.0.0.1:8080/"); err != nil || got != "http://127.0.0.1:8080" {
		t.Fatalf("valid URL = (%q, %v)", got, err)
	}
	for _, bad := range []string{"", "ftp://example.com", "http://user:pass@example.com", "http://example.com?a=1", "http://example.com#f"} {
		if _, err := clientapp.ValidateServerURL(bad); err == nil {
			t.Fatalf("expected invalid URL error for %q", bad)
		}
	}
}

func TestLoginHealthExecLogout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/query":
			if r.Header.Get("Authorization") != "Bearer tok-1" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"completed","output":{"user":"alice"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), ".hbots", clientcfg.DefaultFileName)
	savedPath, cleanURL, err := clientapp.Login(cfgPath, srv.URL+"/", "tok-1", nil)
	if err != nil || savedPath != cfgPath || cleanURL != srv.URL {
		t.Fatalf("Login = (%q, %q, %v)", savedPath, cleanURL, err)
	}

	rt := clientapp.RuntimeOptions{ConfigPath: cfgPath}
	health, err := clientapp.Health(context.Background(), rt)
	if err != nil || health.Status != "ok" {
		t.Fatalf("Health = %+v err=%v", health, err)
	}

	res, err := clientapp.Exec(context.Background(), rt, true, "auth.me", map[string]any{})
	if err != nil || res.Status != "completed" {
		t.Fatalf("Exec = %+v err=%v", res, err)
	}

	_, cleared, err := clientapp.Logout(cfgPath)
	if err != nil || !cleared {
		t.Fatalf("Logout cleared=%v err=%v", cleared, err)
	}
}
