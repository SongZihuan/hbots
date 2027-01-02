package app_test

import (
	"bytes"
	"context"
	"errors"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/secret"
)

func doOpsReq(t *testing.T, method, url, token, body string) httpResp {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return httpResp{status: resp.StatusCode, body: string(raw), contentType: resp.Header.Get("Content-Type")}
}

type startedGateway struct {
	execBase   string
	opsBase    string
	adminID    string
	adminToken string
	botID      string
	botToken   string
	cfg        config.Config
	pair       *opsapi.PairManager
}

func startGatewayWithOptions(t *testing.T, splitOps bool) startedGateway {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keys", name), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"auth.me.star": `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"pipeline.list.star": `pipeline(name = "pipeline.list", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`,
		"admin.action.star": `pipeline(name = "admin.action", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, "pipelines", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	allocAddr := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}
	execAddr := allocAddr()
	opsAddr := ""
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + execAddr + "\"\n"
	if splitOps {
		opsAddr = allocAddr()
		cfgYAML += "    ops_addr: \"" + opsAddr + "\"\n"
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	authSvc, err := auth.NewService(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey})
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	adminToken, _, err := authSvc.IssueToken(adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	botUser, err := authSvc.CreateUser("worker-bot", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	botToken, _, err := authSvc.IssueToken(botUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := authSvc.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
	pm := opsapi.NewPairManager()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- func() error { h, err := app.New(cfg); if err != nil { return err }; return h.ServeWithOptions(ctx, app.ServeOptions{Pair: pm}) }() }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("app Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + execAddr + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				opsBase := "http://" + execAddr
				if opsAddr != "" {
					opsBase = "http://" + opsAddr
				}
				return startedGateway{
					execBase:   "http://" + execAddr,
					opsBase:    opsBase,
					adminID:    adminUser.ID,
					adminToken: adminToken,
					botID:      botUser.ID,
					botToken:   botToken,
					cfg:        cfg,
					pair:       pm,
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("gateway healthz timeout")
	return startedGateway{}
}

func TestOpsAuthEnforcementAndStatus(t *testing.T) {
	gw := startGatewayWithOptions(t, false)

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/ops/status", ""},
		{http.MethodGet, "/v1/ops/users", ""},
		{http.MethodPost, "/v1/ops/users", `{"name":"x","roles":["bot"]}`},
		{http.MethodPut, "/v1/ops/users/" + gw.botID + "/roles", `{"roles":["bot"]}`},
		{http.MethodPost, "/v1/ops/users/" + gw.botID + "/freeze", ""},
		{http.MethodPost, "/v1/ops/users/" + gw.botID + "/unfreeze", ""},
		{http.MethodPost, "/v1/ops/users/" + gw.botID + "/tokens", ""},
		{http.MethodGet, "/v1/ops/users/" + gw.botID + "/tokens", ""},
		{http.MethodDelete, "/v1/ops/users/" + gw.botID + "/tokens/nonexistent", ""},
		{http.MethodGet, "/v1/ops/secrets/public-key", ""},
		{http.MethodGet, "/v1/ops/secrets", ""},
		{http.MethodPut, "/v1/ops/secrets/k", `{"sealed":"AAAA"}`},
		{http.MethodDelete, "/v1/ops/secrets/k", ""},
		{http.MethodGet, "/v1/ops/pipelines", ""},
		{http.MethodPost, "/v1/ops/pipelines/check", `{"content":"pipeline(name=\"x\", kind=\"query\")\ndef guard(ctx, inputs): return True\ndef run(ctx, inputs): return {}"}`},
		{http.MethodGet, "/v1/ops/pipelines/auth.me", ""},
		{http.MethodPut, "/v1/ops/pipelines/demo.p", `{"content":"pipeline(name=\"demo.p\", kind=\"query\")\ndef guard(ctx, inputs): return True\ndef run(ctx, inputs): return {}"}`},
		{http.MethodDelete, "/v1/ops/pipelines/auth.me", ""},
		{http.MethodGet, "/v1/ops/webhooks", ""},
		{http.MethodPost, "/v1/ops/webhooks", `{"target":"*","url":"https://example.com/hook"}`},
		{http.MethodPut, "/v1/ops/webhooks/x", `{"target":"*","url":"https://example.com/hook"}`},
		{http.MethodDelete, "/v1/ops/webhooks/x", ""},
		{http.MethodPost, "/v1/ops/webhooks/x/test", ""},
		{http.MethodGet, "/v1/ops/nonexistent", ""},
	}
	for _, ep := range endpoints {
		// No token -> 401.
		if resp := doOpsReq(t, ep.method, gw.opsBase+ep.path, "", ep.body); resp.status != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated = %d %s, want 401", ep.method, ep.path, resp.status, resp.body)
		}
		// Invalid token -> 401.
		if resp := doOpsReq(t, ep.method, gw.opsBase+ep.path, "invalid-token", ep.body); resp.status != http.StatusUnauthorized {
			t.Fatalf("%s %s invalid token = %d %s, want 401", ep.method, ep.path, resp.status, resp.body)
		}
		// Query-string token without Authorization header -> 401.
		if resp := doOpsReq(t, ep.method, gw.opsBase+ep.path+"?token="+gw.adminToken, "", ep.body); resp.status != http.StatusUnauthorized {
			t.Fatalf("%s %s query token = %d %s, want 401", ep.method, ep.path, resp.status, resp.body)
		}
		// Authenticated non-admin -> 403.
		if resp := doOpsReq(t, ep.method, gw.opsBase+ep.path, gw.botToken, ep.body); resp.status != http.StatusForbidden {
			t.Fatalf("%s %s non-admin = %d %s, want 403", ep.method, ep.path, resp.status, resp.body)
		}
	}

	// Admin status check.
	req, err := http.NewRequest(http.MethodGet, gw.opsBase+"/v1/ops/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+gw.adminToken)
	rawResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawResp.Body.Close() }()
	if rawResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/ops/status = %d", rawResp.StatusCode)
	}
	if rawResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rawResp.Header.Get("Cache-Control"))
	}
	var st commonopsapi.StatusResponse
	if err := json.NewDecoder(rawResp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Status != "running" || st.Version == "" || st.StartedAt.IsZero() || st.Addr == "" || st.OpsAddr != "" {
		t.Fatalf("unexpected status payload: %+v", st)
	}
	pubBytes, err := base64.StdEncoding.DecodeString(st.SealPublicKey)
	if err != nil || len(pubBytes) != 32 {
		t.Fatalf("invalid seal_public_key in status: %q (len=%d err=%v)", st.SealPublicKey, len(pubBytes), err)
	}
}

func TestOpsUserAndTokenLifecycle(t *testing.T) {
	gw := startGatewayWithOptions(t, false)

	// Validation errors on create.
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users", gw.adminToken, `{bad`); resp.status != http.StatusBadRequest {
		t.Fatalf("bad json create = %d", resp.status)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users", gw.adminToken, `{"name":"","roles":["bot"]}`); resp.status != http.StatusBadRequest {
		t.Fatalf("empty name create = %d", resp.status)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users", gw.adminToken, `{"name":"alice","roles":[]}`); resp.status != http.StatusBadRequest {
		t.Fatalf("empty roles create = %d", resp.status)
	}

	// Create user.
	createdResp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users", gw.adminToken, `{"name":"alice","roles":["ops"]}`)
	if createdResp.status != http.StatusCreated {
		t.Fatalf("create user = %d %s", createdResp.status, createdResp.body)
	}
	var alice struct {
		ID     string   `json:"id"`
		Name   string   `json:"name"`
		Status string   `json:"status"`
		Roles  []string `json:"roles"`
	}
	if err := json.Unmarshal([]byte(createdResp.body), &alice); err != nil {
		t.Fatal(err)
	}
	if alice.ID == "" || alice.Name != "alice" || alice.Status != "active" || !slices.Equal(alice.Roles, []string{"ops"}) {
		t.Fatalf("unexpected created user: %+v", alice)
	}

	// List users includes alice.
	listResp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/users", gw.adminToken, "")
	if listResp.status != http.StatusOK || !strings.Contains(listResp.body, alice.ID) {
		t.Fatalf("list users = %d %s", listResp.status, listResp.body)
	}

	// Issue token for alice.
	issueResp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users/"+alice.ID+"/tokens", gw.adminToken, "")
	if issueResp.status != http.StatusCreated {
		t.Fatalf("issue token = %d %s", issueResp.status, issueResp.body)
	}
	var issued struct {
		ID      string `json:"id"`
		UserID  string `json:"user_id"`
		Token   string `json:"token"`
		Revoked bool   `json:"revoked"`
	}
	if err := json.Unmarshal([]byte(issueResp.body), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.ID == "" || issued.UserID != alice.ID || issued.Token == "" || issued.Revoked {
		t.Fatalf("unexpected issued token: %+v", issued)
	}

	// List tokens for alice: metadata only, never plaintext or hash.
	listTokResp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/users/"+alice.ID+"/tokens", gw.adminToken, "")
	if listTokResp.status != http.StatusOK || !strings.Contains(listTokResp.body, issued.ID) {
		t.Fatalf("list tokens = %d %s", listTokResp.status, listTokResp.body)
	}
	if strings.Contains(listTokResp.body, issued.Token) || strings.Contains(strings.ToLower(listTokResp.body), "hash") {
		t.Fatalf("list tokens leaked sensitive material: %s", listTokResp.body)
	}

	// Alice lacks admin role -> 403 on /v1/ops/status.
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", issued.Token, ""); resp.status != http.StatusForbidden {
		t.Fatalf("alice before promotion status = %d, want 403", resp.status)
	}

	// Promote alice to admin -> 200 on /v1/ops/status.
	rolesResp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/users/"+alice.ID+"/roles", gw.adminToken, `{"roles":["admin","ops"]}`)
	if rolesResp.status != http.StatusOK || !strings.Contains(rolesResp.body, `"admin"`) {
		t.Fatalf("set roles = %d %s", rolesResp.status, rolesResp.body)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", issued.Token, ""); resp.status != http.StatusOK {
		t.Fatalf("alice after promotion status = %d %s, want 200", resp.status, resp.body)
	}

	// Freeze alice -> her token immediately fails with 401; issuing a new token fails with 409.
	freezeResp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users/"+alice.ID+"/freeze", gw.adminToken, "")
	if freezeResp.status != http.StatusOK || !strings.Contains(freezeResp.body, `"frozen"`) {
		t.Fatalf("freeze = %d %s", freezeResp.status, freezeResp.body)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", issued.Token, ""); resp.status != http.StatusUnauthorized {
		t.Fatalf("frozen alice status = %d, want 401", resp.status)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users/"+alice.ID+"/tokens", gw.adminToken, ""); resp.status != http.StatusConflict {
		t.Fatalf("issue token for frozen user = %d, want 409", resp.status)
	}

	// Last active admin protection: admin cannot be frozen or demoted while alice is frozen.
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users/"+gw.adminID+"/freeze", gw.adminToken, ""); resp.status != http.StatusConflict {
		t.Fatalf("freeze last active admin = %d, want 409", resp.status)
	}
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/users/"+gw.adminID+"/roles", gw.adminToken, `{"roles":["ops"]}`); resp.status != http.StatusConflict {
		t.Fatalf("demote last active admin = %d, want 409", resp.status)
	}

	// Unfreeze alice -> her token works again.
	unfreezeResp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users/"+alice.ID+"/unfreeze", gw.adminToken, "")
	if unfreezeResp.status != http.StatusOK || !strings.Contains(unfreezeResp.body, `"active"`) {
		t.Fatalf("unfreeze = %d %s", unfreezeResp.status, unfreezeResp.body)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", issued.Token, ""); resp.status != http.StatusOK {
		t.Fatalf("unfrozen alice status = %d, want 200", resp.status)
	}

	// Demote alice back to ops -> 403 on /v1/ops/status.
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/users/"+alice.ID+"/roles", gw.adminToken, `{"roles":["ops"]}`); resp.status != http.StatusOK {
		t.Fatalf("demote alice = %d %s", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", issued.Token, ""); resp.status != http.StatusForbidden {
		t.Fatalf("demoted alice status = %d, want 403", resp.status)
	}

	// Revoking alice's token under a different user ID fails with 404.
	if resp := doOpsReq(t, http.MethodDelete, gw.opsBase+"/v1/ops/users/"+gw.botID+"/tokens/"+issued.ID, gw.adminToken, ""); resp.status != http.StatusNotFound {
		t.Fatalf("mismatched user token revoke = %d, want 404", resp.status)
	}

	// Revoke alice's token -> immediately fails auth with 401 and shows revoked=true in token list.
	revokeResp := doOpsReq(t, http.MethodDelete, gw.opsBase+"/v1/ops/users/"+alice.ID+"/tokens/"+issued.ID, gw.adminToken, "")
	if revokeResp.status != http.StatusOK || !strings.Contains(revokeResp.body, `"revoked":true`) {
		t.Fatalf("revoke token = %d %s", revokeResp.status, revokeResp.body)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", issued.Token, ""); resp.status != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", resp.status)
	}
	afterList := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/users/"+alice.ID+"/tokens", gw.adminToken, "")
	if afterList.status != http.StatusOK || !strings.Contains(afterList.body, `"revoked":true`) {
		t.Fatalf("list tokens after revoke = %d %s", afterList.status, afterList.body)
	}

	// Unknown user ID returns 404.
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/users/no-such-user/tokens", gw.adminToken, ""); resp.status != http.StatusNotFound {
		t.Fatalf("unknown user list tokens = %d, want 404", resp.status)
	}
}

func TestOpsSecretsSealedWriteOnlyNoPlaintextReadback(t *testing.T) {
	gw := startGatewayWithOptions(t, false)

	// Fetch public key from dedicated endpoint and verify it matches /v1/ops/status.
	pkResp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/secrets/public-key", gw.adminToken, "")
	if pkResp.status != http.StatusOK {
		t.Fatalf("GET /v1/ops/secrets/public-key = %d %s", pkResp.status, pkResp.body)
	}
	var pk struct {
		Algorithm string `json:"algorithm"`
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal([]byte(pkResp.body), &pk); err != nil {
		t.Fatal(err)
	}
	statusResp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", gw.adminToken, "")
	var st commonopsapi.StatusResponse
	if err := json.Unmarshal([]byte(statusResp.body), &st); err != nil {
		t.Fatal(err)
	}
	if pk.PublicKey == "" || pk.PublicKey != st.SealPublicKey {
		t.Fatalf("public key mismatch: endpoint=%q status=%q", pk.PublicKey, st.SealPublicKey)
	}
	pubKey, err := base64.StdEncoding.DecodeString(pk.PublicKey)
	if err != nil || len(pubKey) != 32 {
		t.Fatalf("decoded public key len=%d err=%v", len(pubKey), err)
	}

	// Reject plaintext upload, invalid base64, tampered payload, and wrong-key ciphertext.
	plaintext := "super-secret-value-never-echo-93"
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, `{"value":"`+plaintext+`"}`); resp.status != http.StatusBadRequest || strings.Contains(resp.body, plaintext) {
		t.Fatalf("plaintext upload = %d %s", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, `{"sealed":"%%%not-base64"}`); resp.status != http.StatusBadRequest {
		t.Fatalf("bad base64 = %d %s", resp.status, resp.body)
	}
	otherPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongSealed, err := secret.Seal(otherPriv.PublicKey().Bytes(), plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, `{"sealed":"`+base64.StdEncoding.EncodeToString(wrongSealed)+`"}`); resp.status != http.StatusBadRequest || strings.Contains(resp.body, plaintext) {
		t.Fatalf("wrong-key sealed = %d %s", resp.status, resp.body)
	}

	// Seal with server's X25519 public key and upload.
	sealed, err := secret.Seal(pubKey, plaintext)
	if err != nil {
		t.Fatalf("secret.Seal: %v", err)
	}
	if bytes.Contains(sealed, []byte(plaintext)) {
		t.Fatal("sealed bytes contain plaintext")
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 0xff
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, `{"sealed":"`+base64.StdEncoding.EncodeToString(tampered)+`"}`); resp.status != http.StatusBadRequest {
		t.Fatalf("tampered sealed = %d %s", resp.status, resp.body)
	}

	encoded := base64.StdEncoding.EncodeToString(sealed)
	putResp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, `{"sealed":"`+encoded+`"}`)
	if putResp.status != http.StatusOK || !strings.Contains(putResp.body, `"api_token"`) {
		t.Fatalf("PUT secret = %d %s", putResp.status, putResp.body)
	}
	if strings.Contains(putResp.body, plaintext) || strings.Contains(putResp.body, encoded) {
		t.Fatalf("PUT secret echoed secret material: %s", putResp.body)
	}

	// List returns name only, never plaintext.
	listResp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/secrets", gw.adminToken, "")
	if listResp.status != http.StatusOK {
		t.Fatalf("GET /v1/ops/secrets = %d %s", listResp.status, listResp.body)
	}
	if strings.Contains(listResp.body, plaintext) {
		t.Fatalf("list secrets leaked plaintext: %s", listResp.body)
	}
	var listed struct {
		Secrets []string `json:"secrets"`
	}
	if err := json.Unmarshal([]byte(listResp.body), &listed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(listed.Secrets, []string{"api_token"}) {
		t.Fatalf("listed secrets = %v, want [api_token]", listed.Secrets)
	}

	// Attempt to read secret value back via GET /v1/ops/secrets/{name} must fail and never return plaintext.
	readBack := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, "")
	if readBack.status != http.StatusMethodNotAllowed && readBack.status != http.StatusNotFound {
		t.Fatalf("GET /v1/ops/secrets/api_token = %d %s, want 405 or 404", readBack.status, readBack.body)
	}
	if strings.Contains(readBack.body, plaintext) {
		t.Fatalf("readback leaked plaintext: %s", readBack.body)
	}

	// Verify server decrypted and persisted the real plaintext in the encrypted store.
	store, err := secret.NewService(secret.Config{
		DBPath:     gw.cfg.Secret.DBPath,
		MasterKey:  gw.cfg.Secret.MasterKey,
		PrivateKey: gw.cfg.Secret.PrivateKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	resolved, err := store.Resolver().Get(context.Background(), "api_token")
	if err != nil || resolved != plaintext {
		t.Fatalf("store.Resolver().Get = %q, %v; want %q", resolved, err, plaintext)
	}

	// Delete secret.
	delResp := doOpsReq(t, http.MethodDelete, gw.opsBase+"/v1/ops/secrets/api_token", gw.adminToken, "")
	if delResp.status != http.StatusOK || strings.Contains(delResp.body, plaintext) {
		t.Fatalf("DELETE secret = %d %s", delResp.status, delResp.body)
	}
	afterDel := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/secrets", gw.adminToken, "")
	if afterDel.status != http.StatusOK || strings.Contains(afterDel.body, "api_token") {
		t.Fatalf("secrets after delete = %d %s", afterDel.status, afterDel.body)
	}
}

func TestOpsNeverExposedViaMCP(t *testing.T) {
	gw := startGatewayWithOptions(t, false)

	init := postMCP(t, gw.execBase, gw.adminToken, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-11-25"},
	})
	if init.status != http.StatusOK || init.session == "" {
		t.Fatalf("mcp initialize = %d %s", init.status, init.body)
	}

	tools := listTools(t, gw.execBase, gw.adminToken, init.session)
	for _, forbidden := range []string{"/v1/ops", "ops.status", "ops.users", "ops.secrets", "ops.pipelines", "ops/pair", "secrets", "users"} {
		if strings.Contains(tools, forbidden) {
			t.Fatalf("MCP tools/list leaked %q: %s", forbidden, tools)
		}
	}

	for i, target := range []struct {
		tool     string
		pipeline string
	}{
		{"query", "/v1/ops/status"},
		{"query", "ops.status"},
		{"query", "/v1/ops/users"},
		{"cmd", "/v1/ops/users"},
		{"query", "/v1/ops/secrets"},
		{"cmd", "/v1/ops/secrets"},
		{"query", "/v1/ops/pipelines"},
		{"cmd", "/v1/ops/pipelines"},
		{"cmd", "/v1/ops/pipelines/check"},
		{"cmd", "/v1/ops/pipelines/demo"},
		{"cmd", "/v1/ops/pair"},
	} {
		resp := postMCP(t, gw.execBase, gw.adminToken, init.session, map[string]any{
			"jsonrpc": "2.0", "id": 100 + i, "method": "tools/call",
			"params": map[string]any{"name": target.tool, "arguments": map[string]any{"pipeline": target.pipeline}},
		})
		if resp.status != http.StatusOK || !strings.Contains(resp.body, `"isError":true`) || !strings.Contains(resp.body, "pipeline not found") {
			t.Fatalf("MCP call %s(%s) should be rejected: %d %s", target.tool, target.pipeline, resp.status, resp.body)
		}
	}
}

func TestOpsPortIsolationWithOpsAddr(t *testing.T) {
	gw := startGatewayWithOptions(t, true)
	if gw.execBase == gw.opsBase {
		t.Fatal("expected distinct execution and ops base URLs")
	}

	// Execution port serves /healthz, /v1/query, /mcp, and MUST NOT serve any /v1/ops/*.
	health, err := http.Get(gw.execBase + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("exec /healthz = %d", health.StatusCode)
	}
	if resp := postREST(t, gw.execBase+"/v1/query", gw.adminToken, map[string]any{"pipeline": "auth.me"}); resp.status != http.StatusOK {
		t.Fatalf("exec /v1/query = %d %s", resp.status, resp.body)
	}
	for _, ep := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/ops/status", ""},
		{http.MethodGet, "/v1/ops/users", ""},
		{http.MethodGet, "/v1/ops/secrets", ""},
		{http.MethodGet, "/v1/ops/pipelines", ""},
		{http.MethodPost, "/v1/ops/pipelines/check", `{"content":"x"}`},
		{http.MethodPut, "/v1/ops/pipelines/demo", `{"content":"x"}`},
		{http.MethodDelete, "/v1/ops/pipelines/auth.me", ""},
		{http.MethodPost, "/v1/ops/pair", `{"code":"abc"}`},
	} {
		if resp := doOpsReq(t, ep.method, gw.execBase+ep.path, gw.adminToken, ep.body); resp.status != http.StatusNotFound {
			t.Fatalf("exec port %s %s = %d %s, want 404", ep.method, ep.path, resp.status, resp.body)
		}
	}

	// Ops port serves /v1/ops/* (with auth enforced) and /v1/ops/pair, and MUST NOT serve execution routes.
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", "", ""); resp.status != http.StatusUnauthorized {
		t.Fatalf("ops port unauth status = %d, want 401", resp.status)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", gw.botToken, ""); resp.status != http.StatusForbidden {
		t.Fatalf("ops port non-admin status = %d, want 403", resp.status)
	}
	stResp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/status", gw.adminToken, "")
	if stResp.status != http.StatusOK {
		t.Fatalf("ops port admin status = %d %s", stResp.status, stResp.body)
	}
	var st commonopsapi.StatusResponse
	if err := json.Unmarshal([]byte(stResp.body), &st); err != nil {
		t.Fatal(err)
	}
	if st.OpsAddr != gw.cfg.Server.HTTP.OpsAddr || st.Addr != gw.cfg.Server.HTTP.Addr {
		t.Fatalf("unexpected split status addrs: %+v", st)
	}

	// Pairing redemption works on ops port without admin token.
	pairIssued, err := gw.pair.Issue(commonopsapi.PairIssueRequest{Recover: gw.adminID})
	if err != nil {
		t.Fatalf("pair.Issue recover: %v", err)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/pair", "", `{"code":"`+pairIssued.Code+`"}`); resp.status != http.StatusOK {
		t.Fatalf("ops port POST /v1/ops/pair = %d %s", resp.status, resp.body)
	}

	// Execution endpoints must not exist on ops port.
	if resp := postREST(t, gw.opsBase+"/v1/query", gw.adminToken, map[string]any{"pipeline": "auth.me"}); resp.status != http.StatusNotFound {
		t.Fatalf("ops port /v1/query = %d, want 404", resp.status)
	}
	if resp := postMCP(t, gw.opsBase, gw.adminToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); resp.status != http.StatusNotFound {
		t.Fatalf("ops port /mcp = %d, want 404", resp.status)
	}
	// Pipelines endpoint works on ops port for admin.
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/pipelines", gw.adminToken, ""); resp.status != http.StatusOK || !strings.Contains(resp.body, `"auth.me"`) {
		t.Fatalf("ops port GET /v1/ops/pipelines = %d %s", resp.status, resp.body)
	}
}

func TestOpsPipelinesLifecycleAndValidation(t *testing.T) {
	gw := startGatewayWithOptions(t, false)
	jsonBody := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// List initial pipelines and verify Cache-Control: no-store.
	req, err := http.NewRequest(http.MethodGet, gw.opsBase+"/v1/ops/pipelines", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+gw.adminToken)
	rawList, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawList.Body.Close() }()
	if rawList.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/ops/pipelines = %d", rawList.StatusCode)
	}
	if rawList.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rawList.Header.Get("Cache-Control"))
	}
	var listed struct {
		Pipelines []struct {
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			Mode     string `json:"mode"`
			FileName string `json:"file_name"`
		} `json:"pipelines"`
	}
	if err := json.NewDecoder(rawList.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Pipelines) != 3 || listed.Pipelines[0].Name != "admin.action" || listed.Pipelines[1].Name != "auth.me" || listed.Pipelines[2].Name != "pipeline.list" {
		t.Fatalf("unexpected initial pipelines: %+v", listed.Pipelines)
	}

	// Check valid pipeline: returns 200 valid=true, does NOT write to disk or load into runtime.
	validV1 := `pipeline(name = "demo.greet", kind = "query", mode = "sync", description = "greeting query")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {"version": "v1", "msg": "hello " + inputs.get("who", "world")}
`
	chkOK := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/pipelines/check", gw.adminToken, jsonBody(map[string]string{
		"name":    "demo.greet",
		"content": validV1,
	}))
	if chkOK.status != http.StatusOK || !strings.Contains(chkOK.body, `"valid":true`) || !strings.Contains(chkOK.body, `"demo.greet"`) {
		t.Fatalf("check valid = %d %s", chkOK.status, chkOK.body)
	}
	if _, err := os.Stat(filepath.Join(gw.cfg.Kernel.PipelinesDir, "demo.greet.star")); !os.IsNotExist(err) {
		t.Fatalf("check must not write to disk, stat err = %v", err)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, ""); resp.status != http.StatusNotFound {
		t.Fatalf("checked-only pipeline must not be loaded: %d %s", resp.status, resp.body)
	}

	// Check invalid syntax -> rejected with clear line/column/reason.
	syntaxErrScript := "pipeline(name = \"demo.bad\", kind = \"query\")\ndef guard(ctx, inputs:\n    return True\n"
	chkSyn := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/pipelines/check", gw.adminToken, jsonBody(map[string]string{
		"name":    "demo.bad",
		"content": syntaxErrScript,
	}))
	if chkSyn.status != http.StatusBadRequest {
		t.Fatalf("check syntax error = %d %s, want 400", chkSyn.status, chkSyn.body)
	}
	var errDetail struct {
		Valid  *bool  `json:"valid"`
		Error  string `json:"error"`
		Reason string `json:"reason"`
		File   string `json:"file"`
		Line   int    `json:"line"`
		Column int    `json:"column"`
	}
	if err := json.Unmarshal([]byte(chkSyn.body), &errDetail); err != nil {
		t.Fatal(err)
	}
	if errDetail.Valid == nil || *errDetail.Valid || errDetail.Line != 2 || errDetail.Column == 0 || errDetail.Reason == "" || errDetail.File != "demo.bad.star" {
		t.Fatalf("unexpected syntax error detail: %+v (body=%s)", errDetail, chkSyn.body)
	}

	// Check invalid schema (invalid kind) -> rejected with line & reason.
	schemaErrScript := "pipeline(name = \"demo.bad\", kind = \"bogus\", mode = \"sync\")\ndef guard(ctx, inputs): return True\ndef run(ctx, inputs): return {}\n"
	chkSchema := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/pipelines/check", gw.adminToken, jsonBody(map[string]string{
		"name":    "demo.bad",
		"content": schemaErrScript,
	}))
	if chkSchema.status != http.StatusBadRequest {
		t.Fatalf("check schema error = %d %s, want 400", chkSchema.status, chkSchema.body)
	}
	if err := json.Unmarshal([]byte(chkSchema.body), &errDetail); err != nil {
		t.Fatal(err)
	}
	if errDetail.Line != 1 || !strings.Contains(errDetail.Reason, "kind=") {
		t.Fatalf("unexpected schema error detail: %+v", errDetail)
	}

	// Check stage-order violation -> rejected with exact line & reason.
	stageErrScript := "pipeline(name = \"demo.bad\", kind = \"query\")\ndef run(ctx, inputs): return {}\n"
	chkStage := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/pipelines/check", gw.adminToken, jsonBody(map[string]string{
		"name":    "demo.bad",
		"content": stageErrScript,
	}))
	if chkStage.status != http.StatusBadRequest {
		t.Fatalf("check stage error = %d %s, want 400", chkStage.status, chkStage.body)
	}
	if err := json.Unmarshal([]byte(chkStage.body), &errDetail); err != nil {
		t.Fatal(err)
	}
	if errDetail.Line != 2 || !strings.Contains(errDetail.Reason, "expected guard* stage") {
		t.Fatalf("unexpected stage error detail: %+v", errDetail)
	}

	// Push valid v1 -> hot reloaded immediately without restart.
	pushV1 := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, jsonBody(map[string]string{
		"content": validV1,
	}))
	if pushV1.status != http.StatusOK || !strings.Contains(pushV1.body, `"demo.greet"`) {
		t.Fatalf("PUT demo.greet = %d %s", pushV1.status, pushV1.body)
	}
	// Immediately executable via /v1/query without restart.
	q1 := postREST(t, gw.execBase+"/v1/query", gw.adminToken, map[string]any{"pipeline": "demo.greet", "inputs": map[string]any{"who": "ops"}})
	if q1.status != http.StatusOK || !strings.Contains(q1.body, `"v1"`) || !strings.Contains(q1.body, `"hello ops"`) {
		t.Fatalf("query demo.greet v1 = %d %s", q1.status, q1.body)
	}
	// Get returns pipeline metadata and full content.
	getV1 := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, "")
	if getV1.status != http.StatusOK {
		t.Fatalf("GET demo.greet = %d %s", getV1.status, getV1.body)
	}
	var got struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(getV1.body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "demo.greet" || got.Content != validV1 {
		t.Fatalf("unexpected GET payload: %+v", got)
	}

	// Push invalid update over existing demo.greet -> rejected; disk and running v1 stay intact.
	pushBad := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, jsonBody(map[string]string{
		"content": syntaxErrScript,
	}))
	if pushBad.status != http.StatusBadRequest || !strings.Contains(pushBad.body, `"line":2`) {
		t.Fatalf("invalid push should return 400 with line: %d %s", pushBad.status, pushBad.body)
	}
	// Push with mismatched declared pipeline name -> rejected; v1 stays intact.
	mismatchScript := strings.Replace(validV1, `"demo.greet"`, `"other.name"`, 1)
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, jsonBody(map[string]string{"content": mismatchScript})); resp.status != http.StatusBadRequest {
		t.Fatalf("mismatched name push = %d %s, want 400", resp.status, resp.body)
	}
	// Verify disk & runtime are completely unchanged (still v1).
	diskBytes, err := os.ReadFile(filepath.Join(gw.cfg.Kernel.PipelinesDir, "demo.greet.star"))
	if err != nil || string(diskBytes) != validV1 {
		t.Fatalf("disk content mutated after failed push: err=%v content=%q", err, string(diskBytes))
	}
	if qStillV1 := postREST(t, gw.execBase+"/v1/query", gw.adminToken, map[string]any{"pipeline": "demo.greet"}); qStillV1.status != http.StatusOK || !strings.Contains(qStillV1.body, `"v1"`) {
		t.Fatalf("runtime state changed after failed push: %d %s", qStillV1.status, qStillV1.body)
	}

	// Push valid v2 -> hot reloaded immediately.
	validV2 := strings.Replace(validV1, `"v1"`, `"v2"`, 1)
	if resp := doOpsReq(t, http.MethodPut, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, jsonBody(map[string]string{"content": validV2})); resp.status != http.StatusOK {
		t.Fatalf("PUT demo.greet v2 = %d %s", resp.status, resp.body)
	}
	if q2 := postREST(t, gw.execBase+"/v1/query", gw.adminToken, map[string]any{"pipeline": "demo.greet"}); q2.status != http.StatusOK || !strings.Contains(q2.body, `"v2"`) {
		t.Fatalf("query demo.greet v2 = %d %s", q2.status, q2.body)
	}

	// Delete demo.greet -> file removed, list/get/query no longer see it.
	if resp := doOpsReq(t, http.MethodDelete, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, ""); resp.status != http.StatusOK || !strings.Contains(resp.body, `"deleted":true`) {
		t.Fatalf("DELETE demo.greet = %d %s", resp.status, resp.body)
	}
	if _, err := os.Stat(filepath.Join(gw.cfg.Kernel.PipelinesDir, "demo.greet.star")); !os.IsNotExist(err) {
		t.Fatalf("deleted pipeline file still exists: %v", err)
	}
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, ""); resp.status != http.StatusNotFound {
		t.Fatalf("GET after delete = %d %s, want 404", resp.status, resp.body)
	}
	if resp := postREST(t, gw.execBase+"/v1/query", gw.adminToken, map[string]any{"pipeline": "demo.greet"}); resp.status != http.StatusNotFound {
		t.Fatalf("query after delete = %d %s, want 404", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodDelete, gw.opsBase+"/v1/ops/pipelines/demo.greet", gw.adminToken, ""); resp.status != http.StatusNotFound {
		t.Fatalf("second DELETE = %d %s, want 404", resp.status, resp.body)
	}
}

func TestOpsPipelinesPathTraversalRejected(t *testing.T) {
	gw := startGatewayWithOptions(t, false)
	validScript := `pipeline(name = "safe.pipe", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
	bodyBytes, err := json.Marshal(map[string]string{"content": validScript})
	if err != nil {
		t.Fatal(err)
	}
	body := string(bodyBytes)

	// Path-traversal and disallowed names in URL path must never succeed or write files.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, rawName := range []string{
		"..%2Fevil",
		"..%5Cevil",
		"%2Fetc%2Fpasswd",
		"sub%2Fpipe",
		"sub%5Cpipe",
		"a..b",
		".hidden",
		"safe.pipe.star",
	} {
		for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
			var rdr io.Reader
			if method == http.MethodPut {
				rdr = strings.NewReader(body)
			}
			req, reqErr := http.NewRequest(method, gw.opsBase+"/v1/ops/pipelines/"+rawName, rdr)
			if reqErr != nil {
				t.Fatal(reqErr)
			}
			req.Header.Set("Authorization", "Bearer "+gw.adminToken)
			if method == http.MethodPut {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, doErr := client.Do(req)
			if doErr != nil {
				t.Fatal(doErr)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				t.Fatalf("%s /v1/ops/pipelines/%s unexpectedly succeeded with %d", method, rawName, resp.StatusCode)
			}
		}
	}

	// Path-traversal in JSON body of check endpoint must return 400.
	for _, payload := range []map[string]string{
		{"name": "../evil", "content": validScript},
		{"name": `..\evil`, "content": validScript},
		{"name": "/etc/passwd", "content": validScript},
		{"file_name": "../evil.star", "content": validScript},
		{"file_name": `sub\evil.star`, "content": validScript},
		{"file_name": "/tmp/evil.star", "content": validScript},
	} {
		raw, _ := json.Marshal(payload)
		if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/pipelines/check", gw.adminToken, string(raw)); resp.status != http.StatusBadRequest {
			t.Fatalf("check traversal %v = %d %s, want 400", payload, resp.status, resp.body)
		}
	}

	// Ensure no unexpected file was created in pipelines dir or parent workspace dir.
	entries, err := os.ReadDir(gw.cfg.Kernel.PipelinesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("unexpected files in pipelines dir after traversal attempts: %d", len(entries))
	}
	if _, err := os.Stat(filepath.Join(gw.cfg.Workspace, "evil.star")); !os.IsNotExist(err) {
		t.Fatalf("traversal created file outside pipelines dir: %v", err)
	}
}

func TestOpsOAuthGrantsAndSessions(t *testing.T) {
	gw := startGatewayWithOptions(t, false)

	// Create regular user and frozen user.
	uResp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users", gw.adminToken, `{"name":"alice","roles":["bot"]}`)
	if uResp.status != http.StatusCreated {
		t.Fatalf("create alice = %d %s", uResp.status, uResp.body)
	}
	var alice struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(uResp.body), &alice)
	u2Resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users", gw.adminToken, `{"name":"bob","roles":["bot"]}`)
	var bob struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(u2Resp.body), &bob)
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/users/"+bob.ID+"/freeze", gw.adminToken, ""); resp.status != http.StatusOK {
		t.Fatalf("freeze bob = %d %s", resp.status, resp.body)
	}

	// Grant validation & error mapping.
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.adminToken, `{"user":"alice"}`); resp.status != http.StatusCreated || !strings.Contains(resp.body, `"code"`) {
		t.Fatalf("grant alice = %d %s", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.adminToken, `{"user":"`+alice.ID+`"}`); resp.status != http.StatusCreated {
		t.Fatalf("grant alice by ID = %d %s", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.adminToken, `{"user":"admin"}`); resp.status != http.StatusCreated || !strings.Contains(resp.body, `"code"`) {
		t.Fatalf("grant admin = %d %s, want 201 with code", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.adminToken, `{"user":"bob"}`); resp.status != http.StatusConflict {
		t.Fatalf("grant frozen = %d %s, want 409", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.adminToken, `{"user":"missing"}`); resp.status != http.StatusNotFound {
		t.Fatalf("grant missing = %d %s, want 404", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.adminToken, `{"user":"   "}`); resp.status != http.StatusBadRequest {
		t.Fatalf("grant blank = %d %s, want 400", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodPost, gw.opsBase+"/v1/ops/oauth/grants", gw.botToken, `{"user":"alice"}`); resp.status != http.StatusForbidden {
		t.Fatalf("non-admin grant = %d %s, want 403", resp.status, resp.body)
	}

	// Empty sessions list & revoking unknown session returns 404.
	if resp := doOpsReq(t, http.MethodGet, gw.opsBase+"/v1/ops/users/"+alice.ID+"/oauth/sessions", gw.adminToken, ""); resp.status != http.StatusOK || !strings.Contains(resp.body, `"sessions":[]`) {
		t.Fatalf("list sessions empty = %d %s", resp.status, resp.body)
	}
	if resp := doOpsReq(t, http.MethodDelete, gw.opsBase+"/v1/ops/users/"+alice.ID+"/oauth/sessions/missing", gw.adminToken, ""); resp.status != http.StatusNotFound {
		t.Fatalf("delete missing session = %d %s, want 404", resp.status, resp.body)
	}
}
