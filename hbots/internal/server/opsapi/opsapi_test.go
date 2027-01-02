package opsapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
)

func TestOpsReadinessGateAndIsolation(t *testing.T) {
	dir := t.TempDir()
	authSvc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(dir, "auth.db"),
		SignKey: []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}

	var ready atomic.Bool
	pm := opsapi.NewPairManager()
	pm.BindAuth(authSvc)
	h := opsapi.NewHandler(opsapi.Options{
		Auth:    authSvc,
		Pair:    pm,
		Version: "1.2.3",
		Addr:    "127.0.0.1:8080",
		OpsAddr: "127.0.0.1:8081",
		Ready:   ready.Load,
	})

	// 未就绪时所有 /v1/ops/* 路由返回 503「服务未就绪」。
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/ops/status", ""},
		{http.MethodPost, "/v1/ops/pair", `{"code":"invalid"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s while not ready: status=%d body=%s, want 503", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), opsapi.ServiceNotReadyMessage) {
			t.Fatalf("%s %s body=%s, want %q", tc.method, tc.path, rec.Body.String(), opsapi.ServiceNotReadyMessage)
		}
	}

	// 就绪后 /v1/ops/status 正常返回，且不暴露执行面路由。
	ready.Store(true)
	req := httptest.NewRequest(http.MethodGet, "/v1/ops/status", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/ops/status = %d %s", rec.Code, rec.Body.String())
	}
	var st commonopsapi.StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Status != "running" || st.Version != "1.2.3" || st.OpsAddr != "127.0.0.1:8081" {
		t.Fatalf("unexpected status: %+v", st)
	}

	gwRec := httptest.NewRecorder()
	h.ServeHTTP(gwRec, httptest.NewRequest(http.MethodPost, "/v1/command", strings.NewReader(`{}`)))
	if gwRec.Code != http.StatusNotFound {
		t.Fatalf("opsapi must not expose /v1/command, got %d", gwRec.Code)
	}
}
