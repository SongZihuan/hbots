package client_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/ops/client"
	"github.com/SongZihuan/hbots/secret"
)

func TestNewRejectsInvalidBaseURL(t *testing.T) {
	for _, bad := range []string{"", "127.0.0.1:8080", "ftp://127.0.0.1:8080", "http://"} {
		if _, err := client.New(bad, "tok", 0); err == nil || !strings.Contains(err.Error(), "无效的服务端 Ops 地址") {
			t.Fatalf("client.New(%q) err = %v, want Chinese invalid URL error", bad, err)
		}
	}
}

func TestSetSecretSealsClientSideNeverSendsPlaintext(t *testing.T) {
	dir := t.TempDir()
	master, priv := make([]byte, 32), make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(priv); err != nil {
		t.Fatal(err)
	}
	svc, err := secret.NewService(secret.Config{
		DBPath:     filepath.Join(dir, "secret.db"),
		MasterKey:  master,
		PrivateKey: priv,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()

	plaintext := "super-secret-plaintext-never-on-wire-95"
	var sawPubKey, sawPut bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ops/secrets/public-key":
			sawPubKey = true
			_ = json.NewEncoder(w).Encode(map[string]string{
				"algorithm":  commonopsapi.SealAlgorithm,
				"public_key": base64.StdEncoding.EncodeToString(svc.PublicKey()),
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/ops/secrets/github_pat":
			sawPut = true
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), plaintext) {
				t.Errorf("wire payload leaked plaintext: %s", raw)
			}
			var body struct {
				Sealed string `json:"sealed"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("decode put body: %v", err)
			}
			sealedBytes, err := base64.StdEncoding.DecodeString(body.Sealed)
			if err != nil {
				t.Errorf("decode base64 sealed: %v", err)
			}
			if err := svc.SetSealed("github_pat", sealedBytes); err != nil {
				t.Errorf("SetSealed: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"name": "github_pat"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl, err := client.New(srv.URL, "admin-tok", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.SetSecret(context.Background(), "github_pat", plaintext); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if !sawPubKey || !sawPut {
		t.Fatalf("expected public-key (%v) and put (%v) calls", sawPubKey, sawPut)
	}
	got, err := svc.Resolver().Get(context.Background(), "github_pat")
	if err != nil || got != plaintext {
		t.Fatalf("decrypted secret = %q err=%v, want %q", got, err, plaintext)
	}
}

func TestSetSecretRejectsBadServerPublicKeyWithoutLeakingPlaintext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"algorithm":  "unknown-algo",
			"public_key": "AAAA",
		})
	}))
	defer srv.Close()

	cl, err := client.New(srv.URL, "admin-tok", 0)
	if err != nil {
		t.Fatal(err)
	}
	plaintext := "top-secret-do-not-leak"
	err = cl.SetSecret(context.Background(), "k", plaintext)
	if err == nil || !strings.Contains(err.Error(), "不支持的服务端密钥封装算法") || strings.Contains(err.Error(), plaintext) {
		t.Fatalf("SetSecret bad algo err = %v", err)
	}
}

func TestFormatAPIErrorProducesClearChineseMessages(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		status int
		body   string
		want   string
	}{
		{"pair 401", "/v1/ops/pair", 401, `{"error":"invalid or expired pairing code"}`, "配对失败"},
		{"auth 401", "/v1/ops/status", 401, `{"error":"unauthorized"}`, "认证失败"},
		{"forbidden 403", "/v1/ops/status", 403, `{"error":"forbidden"}`, "权限不足"},
		{"not found 404", "/v1/ops/pipelines/x", 404, `{"error":"pipeline not found"}`, "目标资源不存在"},
		{"conflict 409", "/v1/ops/users/1/freeze", 409, `{"error":"cannot freeze last active admin"}`, "操作冲突"},
		{"pipeline syntax 400", "/v1/ops/pipelines/check", 400, `{"valid":false,"file":"a.star","line":2,"column":5,"reason":"got ':'"}`, "流水线校验失败（a.star:2:5）"},
		{"pipeline reload 500", "/v1/ops/pipelines/a", 500, `{"error":"reload failed","rollback_status":"rolled_back"}`, "流水线重载失败（回滚状态：rolled_back）"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			cl, err := client.New(srv.URL, "admin-tok", 0)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.path {
			case "/v1/ops/pair":
				_, err = cl.Pair(context.Background(), "code", "admin")
			case "/v1/ops/pipelines/check":
				_, err = cl.CheckPipeline(context.Background(), "a", "a.star", "bad")
			case "/v1/ops/pipelines/a":
				_, err = cl.PushPipeline(context.Background(), "a", "bad")
			case "/v1/ops/pipelines/x":
				_, err = cl.GetPipeline(context.Background(), "x")
			case "/v1/ops/users/1/freeze":
				_, err = cl.FreezeUser(context.Background(), "1")
			default:
				_, err = cl.Status(context.Background())
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestWebhookClientMethods(t *testing.T) {
	var seenUpsertBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ops/webhooks":
			_ = json.NewEncoder(w).Encode(map[string]any{"webhooks": []commonopsapi.Webhook{{ID: "wh1", Target: "*", URL: "https://example.com", Enabled: true, HasSecret: true, HeaderNames: []string{"X-A"}}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ops/webhooks":
			raw, _ := io.ReadAll(r.Body)
			seenUpsertBodies = append(seenUpsertBodies, string(raw))
			_ = json.NewEncoder(w).Encode(commonopsapi.Webhook{ID: "wh1", Target: "*", URL: "https://example.com", Enabled: true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ops/webhooks/wh1/test":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "wh1", "ok": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ops/webhooks/fail/test":
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "webhook test delivery failed: webhook status 500"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ops/webhooks/missing/test":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "webhook not found"})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/ops/webhooks/wh1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "wh1", "deleted": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl, err := client.New(srv.URL, "admin-tok", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	list, err := cl.ListWebhooks(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "wh1" || !list[0].HasSecret {
		t.Fatalf("ListWebhooks = %+v err=%v", list, err)
	}
	// nil Headers encodes as null; omitted Enabled is absent.
	if _, err := cl.UpsertWebhook(ctx, commonopsapi.WebhookUpsertRequest{ID: "wh1", URL: "https://example.com"}); err != nil {
		t.Fatal(err)
	}
	// empty non-nil Headers encodes as {}; explicit Enabled encodes.
	disabled := false
	if _, err := cl.UpsertWebhook(ctx, commonopsapi.WebhookUpsertRequest{ID: "wh1", Headers: map[string]string{}, Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if len(seenUpsertBodies) != 2 || !strings.Contains(seenUpsertBodies[0], `"headers":null`) || strings.Contains(seenUpsertBodies[0], `"enabled"`) {
		t.Fatalf("unexpected first upsert body: %v", seenUpsertBodies)
	}
	if !strings.Contains(seenUpsertBodies[1], `"headers":{}`) || !strings.Contains(seenUpsertBodies[1], `"enabled":false`) {
		t.Fatalf("unexpected second upsert body: %s", seenUpsertBodies[1])
	}
	if err := cl.TestWebhook(ctx, "wh1"); err != nil {
		t.Fatalf("TestWebhook ok: %v", err)
	}
	if err := cl.TestWebhook(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "目标资源不存在") {
		t.Fatalf("TestWebhook missing err = %v", err)
	}
	if err := cl.TestWebhook(ctx, "fail"); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("TestWebhook fail err = %v", err)
	}
	if err := cl.DeleteWebhook(ctx, "wh1"); err != nil {
		t.Fatalf("DeleteWebhook: %v", err)
	}
}

func TestOAuthOpsClientMethodsAnd403Formatting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ops/oauth/grants":
			var body struct {
				User string `json:"user"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.User {
			case "alice":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "abc123", "user_id": "u1", "username": "alice", "expires_at": "2026-12-25T12:10:00Z"})
			case "admin":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "adm456", "user_id": "u-admin", "username": "admin", "expires_at": "2026-12-25T12:10:00Z"})
			case "custom-forbidden":
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "自定义拒绝原因"})
			default:
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "forbidden: admin role required"})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ops/users/u1/oauth/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []map[string]any{{"family_id": "fam1", "client_id": "c1", "user_id": "u1", "scope": "mcp", "created_at": "2026-12-25T12:00:00Z", "expires_at": "2027-01-24T12:00:00Z"}}})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/ops/users/u1/oauth/sessions/fam1":
			_ = json.NewEncoder(w).Encode(map[string]any{"revoked": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl, err := client.New(srv.URL, "admin-tok", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	g, err := cl.IssueOAuthGrant(ctx, " alice ")
	if err != nil || g.Code != "abc123" || g.UserID != "u1" {
		t.Fatalf("IssueOAuthGrant = %+v, err=%v", g, err)
	}
	gAdmin, err := cl.IssueOAuthGrant(ctx, "admin")
	if err != nil || gAdmin.Code != "adm456" || gAdmin.UserID != "u-admin" {
		t.Fatalf("IssueOAuthGrant(admin) = %+v, err=%v", gAdmin, err)
	}
	if _, err := cl.IssueOAuthGrant(ctx, "custom-forbidden"); err == nil || !strings.Contains(err.Error(), "操作被拒绝（HTTP 403）：自定义拒绝原因") {
		t.Fatalf("custom 403 err = %v", err)
	}
	if _, err := cl.IssueOAuthGrant(ctx, "other"); err == nil || !strings.Contains(err.Error(), "缺少 admin 管理员权限") {
		t.Fatalf("role 403 err = %v", err)
	}
	sessions, err := cl.ListOAuthSessions(ctx, "u1")
	if err != nil || len(sessions) != 1 || sessions[0].FamilyID != "fam1" {
		t.Fatalf("ListOAuthSessions = %+v, err=%v", sessions, err)
	}
	if err := cl.RevokeOAuthSession(ctx, "u1", "fam1"); err != nil {
		t.Fatalf("RevokeOAuthSession: %v", err)
	}
}
