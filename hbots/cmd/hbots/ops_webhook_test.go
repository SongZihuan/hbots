package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

func TestOpsWebhookCLIEndToEnd(t *testing.T) {
	srv := startRemoteOpsServer(t, true)
	t.Setenv("HBOTS_CONFIG", "")
	t.Setenv("HBOTS_OPS_URL", "")
	t.Setenv("HBOTS_OPS_TOKEN", "")

	cfgPath := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
	issued, err := srv.pair.Issue(gateway.PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := execute(t, "ops", "pair", "--config", cfgPath, "--ops-url", srv.opsBase, issued.Code); err != nil {
		t.Fatalf("ops pair: %v\n%s", err, out)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = loaded

	var mu sync.Mutex
	var gotPath, gotAuth, gotComma, gotSig string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("X-Token")
		gotComma = r.Header.Get("X-List")
		gotSig = r.Header.Get("webhook-signature")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	secret1 := "whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	secret2 := "whsec_" + base64.StdEncoding.EncodeToString([]byte("fedcba9876543210fedcba9876543210"))
	hdrSecret := "header-secret-cli-val"

	// Create via stdin with secret and headers (including comma value).
	setOut, err := executeIn(t, secret1+"\n", "ops", "webhook", "set", "--config", cfgPath,
		"--to", "user:bot-1", "--url", target.URL+"/v1", "--secret-stdin",
		"--header", "X-Token="+hdrSecret, "--header", "X-List=a,b")
	if err != nil {
		t.Fatalf("webhook set: %v\n%s", err, setOut)
	}
	if strings.Contains(setOut, secret1) || strings.Contains(setOut, hdrSecret) {
		t.Fatalf("webhook set leaked secret/header: %s", setOut)
	}
	whID := fieldValue(t, setOut, "id=")
	if !strings.Contains(setOut, "enabled=true") || !strings.Contains(setOut, "has_secret=true") || !strings.Contains(setOut, "headers=X-List,X-Token") {
		t.Fatalf("unexpected set output: %s", setOut)
	}

	// List is redacted.
	listOut, err := execute(t, "ops", "webhook", "list", "--config", cfgPath)
	if err != nil || !strings.Contains(listOut, whID) || strings.Contains(listOut, secret1) || strings.Contains(listOut, hdrSecret) {
		t.Fatalf("webhook list: err=%v out=%s", err, listOut)
	}

	// Test delivery confirms headers (including comma) and signature.
	testOut, err := execute(t, "ops", "webhook", "test", "--config", cfgPath, whID)
	if err != nil || !strings.Contains(testOut, "测试投递成功") {
		t.Fatalf("webhook test: err=%v out=%s", err, testOut)
	}
	mu.Lock()
	if gotPath != "/v1" || gotAuth != hdrSecret || gotComma != "a,b" || gotSig == "" {
		t.Fatalf("delivery mismatch path=%q auth=%q comma=%q sig=%q", gotPath, gotAuth, gotComma, gotSig)
	}
	mu.Unlock()

	// Disable webhook.
	disOut, err := execute(t, "ops", "webhook", "set", "--config", cfgPath, "--id", whID, "--disabled")
	if err != nil || !strings.Contains(disOut, "enabled=false") || !strings.Contains(disOut, "has_secret=true") || !strings.Contains(disOut, "headers=X-List,X-Token") {
		t.Fatalf("webhook disable: err=%v out=%s", err, disOut)
	}

	// Update URL without --header or --disabled -> preserves disabled, headers, secret.
	updOut, err := execute(t, "ops", "webhook", "set", "--config", cfgPath, "--id", whID, "--url", target.URL+"/v2")
	if err != nil || !strings.Contains(updOut, "enabled=false") || !strings.Contains(updOut, "has_secret=true") || !strings.Contains(updOut, "headers=X-List,X-Token") {
		t.Fatalf("webhook update url: err=%v out=%s", err, updOut)
	}

	// Rotate secret via --secret-file and re-enable via --disabled=false.
	secFile := filepath.Join(t.TempDir(), "wh.secret")
	if err := os.WriteFile(secFile, []byte(secret2+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rotOut, err := execute(t, "ops", "webhook", "set", "--config", cfgPath, "--id", whID, "--secret-file", secFile, "--disabled=false")
	if err != nil || !strings.Contains(rotOut, "enabled=true") || !strings.Contains(rotOut, "has_secret=true") || strings.Contains(rotOut, secret2) {
		t.Fatalf("webhook rotate: err=%v out=%s", err, rotOut)
	}
	mu.Lock()
	gotPath, gotAuth, gotSig = "", "", ""
	mu.Unlock()
	if _, err := execute(t, "ops", "webhook", "test", "--config", cfgPath, whID); err != nil {
		t.Fatalf("webhook test v2: %v", err)
	}
	mu.Lock()
	if gotPath != "/v2" || gotAuth != hdrSecret || gotSig == "" {
		t.Fatalf("v2 delivery mismatch path=%q auth=%q sig=%q", gotPath, gotAuth, gotSig)
	}
	mu.Unlock()

	// Clear secret.
	clrOut, err := execute(t, "ops", "webhook", "set", "--config", cfgPath, "--id", whID, "--clear-secret")
	if err != nil || !strings.Contains(clrOut, "has_secret=false") {
		t.Fatalf("webhook clear-secret: err=%v out=%s", err, clrOut)
	}

	// Delete twice (200 then 404) and test missing (404).
	delOut, err := execute(t, "ops", "webhook", "delete", "--config", cfgPath, whID)
	if err != nil || !strings.Contains(delOut, "已删除 Webhook："+whID) {
		t.Fatalf("webhook delete: err=%v out=%s", err, delOut)
	}
	if _, err := execute(t, "ops", "webhook", "delete", "--config", cfgPath, whID); err == nil || !strings.Contains(err.Error(), "目标资源不存在") {
		t.Fatalf("second delete err = %v", err)
	}
	if _, err := execute(t, "ops", "webhook", "test", "--config", cfgPath, whID); err == nil || !strings.Contains(err.Error(), "目标资源不存在") {
		t.Fatalf("test missing err = %v", err)
	}
}

func TestOpsWebhookCLIRejectsPlaintextSecretFlagAndInvalidInput(t *testing.T) {
	opsCmd := newOpsCmd()
	whCmd, _, err := opsCmd.Find([]string{"webhook", "set"})
	if err != nil {
		t.Fatalf("find webhook set: %v", err)
	}
	if whCmd.Flags().Lookup("secret") != nil {
		t.Fatal("webhook set must not expose plaintext --secret flag")
	}
	if _, err := execute(t, "ops", "webhook", "set", "--to", "*", "--url", "https://example.com", "--secret", "bad"); err == nil || !strings.Contains(err.Error(), "unknown flag: --secret") {
		t.Fatalf("expected --secret flag to be rejected, got: %v", err)
	}

	t.Setenv("HBOTS_OPS_URL", "http://127.0.0.1:1")
	t.Setenv("HBOTS_OPS_TOKEN", "dummy")

	if _, err := execute(t, "ops", "webhook", "set", "--to", "*", "--url", "https://example.com", "--secret-stdin", "--clear-secret"); err == nil || !strings.Contains(err.Error(), "不能同时使用") {
		t.Fatalf("mutually exclusive secret flags err = %v", err)
	}
	if _, err := execute(t, "ops", "webhook", "set"); err == nil || !strings.Contains(err.Error(), "必须指定 --to 和 --url") {
		t.Fatalf("missing to/url err = %v", err)
	}
	badHdr := "no-equals-secret-value"
	if _, err := execute(t, "ops", "webhook", "set", "--to", "*", "--url", "https://example.com", "--header", badHdr); err == nil || !strings.Contains(err.Error(), "无效的请求头格式") || strings.Contains(err.Error(), badHdr) {
		t.Fatalf("bad header err = %v", err)
	}
	if _, err := executeIn(t, "\n", "ops", "webhook", "set", "--to", "*", "--url", "https://example.com", "--secret-stdin"); err == nil || !strings.Contains(err.Error(), "密钥值不能为空") {
		t.Fatalf("empty stdin secret err = %v", err)
	}
	helpOut, err := execute(t, "ops", "webhook", "--help")
	if err != nil || !strings.Contains(helpOut, "远程管理出站 Webhook") {
		t.Fatalf("webhook help err=%v out=%s", err, helpOut)
	}
}
