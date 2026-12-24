package ops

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

	"github.com/SongZihuan/hbots/secret"
)

func TestNewRejectsInvalidBaseURL(t *testing.T) {
	for _, bad := range []string{"", "127.0.0.1:8080", "ftp://127.0.0.1:8080", "http://"} {
		if _, err := New(bad, "tok", 0); err == nil || !strings.Contains(err.Error(), "无效的服务端 Ops 地址") {
			t.Fatalf("New(%q) err = %v, want Chinese invalid URL error", bad, err)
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
				"algorithm":  sealAlgorithm,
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

	cl, err := New(srv.URL, "admin-tok", 0)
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

	cl, err := New(srv.URL, "admin-tok", 0)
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
			err := formatAPIError(tc.path, tc.status, []byte(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want substring %q", err, tc.want)
			}
		})
	}
}
