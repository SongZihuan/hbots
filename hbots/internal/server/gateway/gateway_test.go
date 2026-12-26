package gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

func TestMCPAndRESTCoexist(t *testing.T) {
	base, adminToken, botToken := startGateway(t)

	health, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = health.Body.Close() }()
	healthBody, _ := io.ReadAll(health.Body)
	if health.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), `"status":"ok"`) {
		t.Fatalf("healthz = %d %s", health.StatusCode, healthBody)
	}

	unauth := postMCP(t, base, "", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if unauth.status != http.StatusUnauthorized || !strings.Contains(unauth.body, "missing bearer token") {
		t.Fatalf("unauth initialize: %d %s", unauth.status, unauth.body)
	}
	bad := postMCP(t, base, "not-a-real-token", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if bad.status != http.StatusUnauthorized {
		t.Fatalf("invalid token initialize: %d %s", bad.status, bad.body)
	}

	init := postMCP(t, base, adminToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
	if init.status != http.StatusOK || init.session == "" {
		t.Fatalf("initialize: %d session=%q body=%s", init.status, init.session, init.body)
	}
	if !strings.Contains(init.body, `"protocolVersion":"2025-11-25"`) {
		t.Fatalf("initialize body = %s", init.body)
	}
	note := postMCP(t, base, adminToken, init.session, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if note.status != http.StatusAccepted {
		t.Fatalf("initialized notification: %d %s", note.status, note.body)
	}
	ping := postMCP(t, base, adminToken, init.session, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	if ping.status != http.StatusOK || !strings.Contains(ping.body, `"result":{}`) {
		t.Fatalf("ping: %d %s", ping.status, ping.body)
	}

	adminTools := listTools(t, base, adminToken, init.session)
	if !strings.Contains(adminTools, `"name":"query"`) || !strings.Contains(adminTools, `"name":"cmd"`) {
		t.Fatalf("admin tools = %s", adminTools)
	}
	if !strings.Contains(adminTools, "admin.action") || !strings.Contains(adminTools, "auth.me") {
		t.Fatalf("admin should see admin.action and auth.me: %s", adminTools)
	}
	if strings.Contains(adminTools, "ops/pair") || strings.Contains(adminTools, "pair") {
		t.Fatalf("MCP must never expose /v1/ops/pair: %s", adminTools)
	}
	opsWrong := postRaw(t, base+"/v1/ops/pair", "", `{"code":"not-a-valid-code"}`)
	if opsWrong.status != http.StatusUnauthorized || !strings.Contains(opsWrong.body, "invalid or expired pairing code") {
		t.Fatalf("POST /v1/ops/pair invalid code = %d %s", opsWrong.status, opsWrong.body)
	}

	botInit := postMCP(t, base, botToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	botTools := listTools(t, base, botToken, botInit.session)
	if !strings.Contains(botTools, "admin.action") {
		t.Fatalf("tools/list must list pipelines by kind without role filtering: %s", botTools)
	}
	if !strings.Contains(botTools, "auth.me") {
		t.Fatalf("bot should see auth.me: %s", botTools)
	}

	query := postMCP(t, base, adminToken, init.session, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "query", "arguments": map[string]any{"pipeline": "auth.me"}},
	})
	if query.status != http.StatusOK || !strings.Contains(query.body, "admin") || strings.Contains(query.body, `"isError":true`) {
		t.Fatalf("query auth.me: %s", query.body)
	}

	denied := postMCP(t, base, botToken, botInit.session, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "cmd", "arguments": map[string]any{"pipeline": "admin.action"}},
	})
	if !strings.Contains(denied.body, `"isError":true`) {
		t.Fatalf("bot cmd admin.action should fail: %s", denied.body)
	}

	restQuery := postREST(t, base+"/v1/query", adminToken, map[string]any{"pipeline": "auth.me"})
	if restQuery.status != http.StatusOK || !strings.Contains(restQuery.body, "admin") {
		t.Fatalf("REST query: %d %s", restQuery.status, restQuery.body)
	}

	restCmd := postREST(t, base+"/v1/command", adminToken, map[string]any{"pipeline": "admin.action"})
	if restCmd.status != http.StatusOK || !strings.Contains(restCmd.body, `"ok":true`) {
		t.Fatalf("REST command: %d %s", restCmd.status, restCmd.body)
	}

	restDenied := postREST(t, base+"/v1/command", botToken, map[string]any{"pipeline": "admin.action"})
	if restDenied.status != http.StatusForbidden {
		t.Fatalf("REST bot command expected 403, got %d %s", restDenied.status, restDenied.body)
	}

	restBadJSON := postRaw(t, base+"/v1/query", adminToken, `{bad`)
	if restBadJSON.status != http.StatusBadRequest {
		t.Fatalf("REST bad json expected 400, got %d %s", restBadJSON.status, restBadJSON.body)
	}

	sse := postMCPAccept(t, base, adminToken, init.session, "text/event-stream", map[string]any{"jsonrpc": "2.0", "id": 6, "method": "ping"})
	if sse.status != http.StatusOK || !strings.Contains(sse.contentType, "text/event-stream") || !strings.Contains(sse.body, "data:") {
		t.Fatalf("sse ping: %d %s %s", sse.status, sse.contentType, sse.body)
	}
}

type httpResp struct {
	status      int
	body        string
	session     string
	contentType string
}

func listTools(t *testing.T, base, token, session string) string {
	t.Helper()
	got := postMCP(t, base, token, session, map[string]any{"jsonrpc": "2.0", "id": 10, "method": "tools/list"})
	if got.status != http.StatusOK {
		t.Fatalf("tools/list: %d %s", got.status, got.body)
	}
	return got.body
}

func postREST(t *testing.T, url, token string, payload map[string]any) httpResp {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return postRaw(t, url, token, string(raw))
}

func postRaw(t *testing.T, url, token, body string) httpResp {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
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

func postMCP(t *testing.T, base, token, session string, payload map[string]any) httpResp {
	t.Helper()
	return postMCPAccept(t, base, token, session, "application/json", payload)
}

func postMCPAccept(t *testing.T, base, token, session, accept string, payload map[string]any) httpResp {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		req.Header.Set("MCP-Session-Id", session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return httpResp{status: resp.StatusCode, body: string(body), session: resp.Header.Get("MCP-Session-Id"), contentType: resp.Header.Get("Content-Type")}
}

func startGateway(t *testing.T) (string, string, string) {
	t.Helper()
	return startGatewayWithPublicURL(t, "")
}

func startGatewayWithPublicURL(t *testing.T, publicURL string) (string, string, string) {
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

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	if publicURL != "" {
		cfgYAML += "    public_url: \"" + publicURL + "\"\n"
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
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
	botUser, err := authSvc.CreateUser("sales-bot", []string{"bot", "sales"})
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.ServeApp(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway ServeApp: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return "http://" + addr, adminToken, botToken
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("gateway healthz timeout")
	return "", "", ""
}

func TestOAuthMetadataAndMCPChallenge(t *testing.T) {
	const publicURL = "https://example.com"
	base, adminToken, _ := startGatewayWithPublicURL(t, publicURL)

	for _, path := range []string{oauth.ProtectedResourcePath, oauth.MCPProtectedResourcePath} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("GET %s = %d ct=%q body=%s", path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		var pr oauth.ProtectedResourceMetadata
		if err := json.Unmarshal(body, &pr); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if pr.Resource != publicURL+"/mcp" || len(pr.AuthorizationServers) != 1 || pr.AuthorizationServers[0] != publicURL {
			t.Fatalf("unexpected protected resource metadata: %#v", pr)
		}

		postReq, _ := http.NewRequest(http.MethodPost, base+path, nil)
		postResp, err := http.DefaultClient.Do(postReq)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, postResp.Body)
		_ = postResp.Body.Close()
		if postResp.StatusCode != http.StatusMethodNotAllowed || postResp.Header.Get("Allow") != http.MethodGet {
			t.Fatalf("POST %s = %d Allow=%q, want 405 GET", path, postResp.StatusCode, postResp.Header.Get("Allow"))
		}
	}

	asResp, err := http.Get(base + oauth.AuthServerMetadataPath)
	if err != nil {
		t.Fatal(err)
	}
	asBody, _ := io.ReadAll(asResp.Body)
	_ = asResp.Body.Close()
	if asResp.StatusCode != http.StatusOK || asResp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET %s = %d ct=%q body=%s", oauth.AuthServerMetadataPath, asResp.StatusCode, asResp.Header.Get("Content-Type"), asBody)
	}
	var as oauth.AuthorizationServerMetadata
	if err := json.Unmarshal(asBody, &as); err != nil {
		t.Fatalf("decode %s: %v", oauth.AuthServerMetadataPath, err)
	}
	if as.Issuer != publicURL || as.AuthorizationEndpoint != publicURL+"/oauth/authorize" || !as.ClientIDMetadataDocumentSupported {
		t.Fatalf("unexpected auth server metadata: %#v", as)
	}

	asPostReq, _ := http.NewRequest(http.MethodPost, base+oauth.AuthServerMetadataPath, nil)
	asPostResp, err := http.DefaultClient.Do(asPostReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, asPostResp.Body)
	_ = asPostResp.Body.Close()
	if asPostResp.StatusCode != http.StatusMethodNotAllowed || asPostResp.Header.Get("Allow") != http.MethodGet {
		t.Fatalf("POST %s = %d Allow=%q, want 405 GET", oauth.AuthServerMetadataPath, asPostResp.StatusCode, asPostResp.Header.Get("Allow"))
	}

	unauthReq, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, unauthResp.Body)
	_ = unauthResp.Body.Close()
	wantWWW := `Bearer realm="mcp", resource_metadata="` + publicURL + `/.well-known/oauth-protected-resource/mcp", scope="mcp"`
	if unauthResp.StatusCode != http.StatusUnauthorized || unauthResp.Header.Get("WWW-Authenticate") != wantWWW {
		t.Fatalf("unauth /mcp = %d WWW-Authenticate=%q, want %q", unauthResp.StatusCode, unauthResp.Header.Get("WWW-Authenticate"), wantWWW)
	}
	if strings.Contains(unauthResp.Header.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("missing token WWW-Authenticate must not contain invalid_token: %q", unauthResp.Header.Get("WWW-Authenticate"))
	}

	// Verify invalid Bearer returns 401 with error="invalid_token" against the live gateway.
	badReq, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	badReq.Header.Set("Authorization", "Bearer not-a-real-token")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badBody, _ := io.ReadAll(badResp.Body)
	_ = badResp.Body.Close()
	wantInvalidWWW := wantWWW + `, error="invalid_token"`
	if badResp.StatusCode != http.StatusUnauthorized || badResp.Header.Get("WWW-Authenticate") != wantInvalidWWW {
		t.Fatalf("invalid token /mcp = %d WWW-Authenticate=%q body=%s, want 401 %q", badResp.StatusCode, badResp.Header.Get("WWW-Authenticate"), badBody, wantInvalidWWW)
	}

	// Verify valid Bearer still succeeds against the live gateway.
	validReq, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	validReq.Header.Set("Authorization", "Bearer "+adminToken)
	validResp, err := http.DefaultClient.Do(validReq)
	if err != nil {
		t.Fatal(err)
	}
	validBody, _ := io.ReadAll(validResp.Body)
	_ = validResp.Body.Close()
	if validResp.StatusCode != http.StatusOK || validResp.Header.Get("MCP-Session-Id") == "" {
		t.Fatalf("valid Bearer initialize = %d session=%q body=%s", validResp.StatusCode, validResp.Header.Get("MCP-Session-Id"), validBody)
	}

	// Verify ?token= backward compatibility against the live gateway.
	qReq, _ := http.NewRequest(http.MethodPost, base+"/mcp?token="+adminToken, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	qResp, err := http.DefaultClient.Do(qReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, qResp.Body)
	_ = qResp.Body.Close()
	if qResp.StatusCode != http.StatusOK || qResp.Header.Get("MCP-Session-Id") == "" {
		t.Fatalf("?token= initialize = %d session=%q", qResp.StatusCode, qResp.Header.Get("MCP-Session-Id"))
	}
}

func TestOAuthRegisterPublicRouteAndPersistence(t *testing.T) {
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
	free := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}
	pubAddr, opsAddr := free(), free()
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + pubAddr + "\"\n    ops_addr: \"" + opsAddr + "\"\n"
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.ServeAppWithOptions(ctx, cfg, gateway.ServeOptions{}) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get("http://" + pubAddr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	reg := postRaw(t, "http://"+pubAddr+oauth.RegistrationPath, "", `{"client_name":"Test","redirect_uris":["https://example.com/cb"]}`)
	if reg.status != http.StatusCreated {
		t.Fatalf("public POST /oauth/register = %d %s, want 201", reg.status, reg.body)
	}
	var created oauth.Client
	if err := json.Unmarshal([]byte(reg.body), &created); err != nil || created.ClientID == "" {
		t.Fatalf("decode registered client: err=%v body=%s", err, reg.body)
	}
	// Ops port must not serve /oauth/register when split from public port.
	opsReg := postRaw(t, "http://"+opsAddr+oauth.RegistrationPath, "", `{"redirect_uris":["https://example.com/cb"]}`)
	if opsReg.status != http.StatusNotFound {
		t.Fatalf("ops POST /oauth/register = %d %s, want 404", opsReg.status, opsReg.body)
	}
	// Public port serves /oauth/authorize; ops port must not.
	pubAuthResp, err := http.Get("http://" + pubAddr + oauth.AuthorizePath)
	if err != nil {
		t.Fatal(err)
	}
	_ = pubAuthResp.Body.Close()
	if pubAuthResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("public GET /oauth/authorize = %d, want 400", pubAuthResp.StatusCode)
	}
	opsAuthResp, err := http.Get("http://" + opsAddr + oauth.AuthorizePath)
	if err != nil {
		t.Fatal(err)
	}
	_ = opsAuthResp.Body.Close()
	if opsAuthResp.StatusCode != http.StatusNotFound {
		t.Fatalf("ops GET /oauth/authorize = %d, want 404", opsAuthResp.StatusCode)
	}
	// Public port serves /oauth/token and /oauth/revoke; ops port must not.
	for _, path := range []string{oauth.TokenPath, oauth.RevokePath} {
		pubResp, err := http.Get("http://" + pubAddr + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = pubResp.Body.Close()
		if pubResp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("public GET %s = %d, want 405", path, pubResp.StatusCode)
		}
		opsResp, err := http.Post("http://"+opsAddr+path, "application/x-www-form-urlencoded", strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		_ = opsResp.Body.Close()
		if opsResp.StatusCode != http.StatusNotFound {
			t.Fatalf("ops POST %s = %d, want 404", path, opsResp.StatusCode)
		}
	}
	// Pair endpoint on ops port continues working.
	opsPair := postRaw(t, "http://"+opsAddr+"/v1/ops/pair", "", `{"code":"invalid"}`)
	if opsPair.status != http.StatusUnauthorized {
		t.Fatalf("ops POST /v1/ops/pair = %d %s, want 401", opsPair.status, opsPair.body)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeAppWithOptions: %v", err)
	}
	store, err := auth.NewService(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	got, err := store.GetOAuthClient(created.ClientID)
	if err != nil || got.ClientID != created.ClientID {
		t.Fatalf("GetOAuthClient after restart = %+v, err=%v", got, err)
	}
}

func TestOAuthEndToEndFlowAndOpsIsolation(t *testing.T) {
	const publicURL = "https://hbots.example.com"
	const redirectURI = "http://127.0.0.1:43210/cb"
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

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
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, "pipelines", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n    public_url: \"" + publicURL + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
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
	botUser, err := authSvc.CreateUser("sales-bot", []string{"bot"})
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.ServeAppWithOptions(ctx, cfg, gateway.ServeOptions{}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("ServeAppWithOptions: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})
	base := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	csrfRe := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

	doForm := func(path string, form url.Values) (int, string) {
		t.Helper()
		resp, err := http.Post(base+path, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	doGETWithBearer := func(path, token string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	doPOSTWithBearer := func(path, token string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// 1. Register client via DCR.
	reg := postRaw(t, base+oauth.RegistrationPath, "", `{"client_name":"MCP Client","redirect_uris":["`+redirectURI+`"],"grant_types":["authorization_code","refresh_token"]}`)
	if reg.status != http.StatusCreated {
		t.Fatalf("DCR register = %d %s", reg.status, reg.body)
	}
	var client oauth.Client
	if err := json.Unmarshal([]byte(reg.body), &client); err != nil || client.ClientID == "" {
		t.Fatalf("decode client: %v %s", err, reg.body)
	}

	issueGrantViaOps := func(user string) auth.OAuthGrant {
		t.Helper()
		resp := postRaw(t, base+"/v1/ops/oauth/grants", adminToken, `{"user":"`+user+`"}`)
		if resp.status != http.StatusCreated {
			t.Fatalf("POST /v1/ops/oauth/grants = %d %s", resp.status, resp.body)
		}
		var g auth.OAuthGrant
		if err := json.Unmarshal([]byte(resp.body), &g); err != nil || g.Code == "" {
			t.Fatalf("decode grant: %v %s", err, resp.body)
		}
		return g
	}

	authorizeAndGetCode := func(userID, resource string) string {
		t.Helper()
		grant := issueGrantViaOps(userID)
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {client.ClientID},
			"redirect_uri":          {redirectURI},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"scope":                 {"mcp"},
			"state":                 {"s1"},
		}
		if resource != "" {
			q.Set("resource", resource)
		}
		getResp, err := http.Get(base + oauth.AuthorizePath + "?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		getBody, _ := io.ReadAll(getResp.Body)
		_ = getResp.Body.Close()
		if getResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /oauth/authorize = %d %s", getResp.StatusCode, getBody)
		}
		var csrfCookie *http.Cookie
		for _, c := range getResp.Cookies() {
			if c.Name == "hbots_oauth_csrf" {
				csrfCookie = c
			}
		}
		m := csrfRe.FindStringSubmatch(string(getBody))
		if csrfCookie == nil || len(m) != 2 {
			t.Fatalf("missing CSRF cookie/field")
		}
		postForm := url.Values{
			"client_id":             {client.ClientID},
			"redirect_uri":          {redirectURI},
			"response_type":         {"code"},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"resource":              {resource},
			"scope":                 {"mcp"},
			"state":                 {"s1"},
			"csrf_token":            {m[1]},
			"grant_code":            {grant.Code},
			"action":                {"approve"},
		}
		req, _ := http.NewRequest(http.MethodPost, base+oauth.AuthorizePath, strings.NewReader(postForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(csrfCookie)
		postResp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, postResp.Body)
		_ = postResp.Body.Close()
		if postResp.StatusCode != http.StatusFound {
			t.Fatalf("POST /oauth/authorize = %d, want 302", postResp.StatusCode)
		}
		loc, err := url.Parse(postResp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		code := loc.Query().Get("code")
		if code == "" {
			t.Fatalf("missing code in redirect %q", loc.String())
		}
		return code
	}

	exchangeCode := func(code, codeVerifier, resource string) (int, oauth.TokenResponse, string) {
		t.Helper()
		form := url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"client_id":     {client.ClientID},
			"redirect_uri":  {redirectURI},
			"code_verifier": {codeVerifier},
		}
		if resource != "" {
			form.Set("resource", resource)
		}
		status, body := doForm(oauth.TokenPath, form)
		var tok oauth.TokenResponse
		_ = json.Unmarshal([]byte(body), &tok)
		return status, tok, body
	}

	// 2. Wrong PKCE fails with 400 invalid_grant.
	badCode := authorizeAndGetCode(botUser.ID, publicURL+"/mcp")
	if st, _, body := exchangeCode(badCode, strings.Repeat("x", 43), publicURL+"/mcp"); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_grant"`) {
		t.Fatalf("wrong PKCE = %d %s, want 400 invalid_grant", st, body)
	}

	// 3. Omitted resource in both authorize and token succeeds.
	noResCode := authorizeAndGetCode(botUser.ID, "")
	stNoRes, tokNoRes, bodyNoRes := exchangeCode(noResCode, verifier, "")
	if stNoRes != http.StatusOK || tokNoRes.AccessToken == "" || tokNoRes.RefreshToken == "" {
		t.Fatalf("omitted resource exchange = %d %s", stNoRes, bodyNoRes)
	}

	// 4. Full flow with explicit resource.
	code := authorizeAndGetCode(botUser.ID, publicURL+"/mcp")
	st, tok1, body := exchangeCode(code, verifier, publicURL+"/mcp")
	if st != http.StatusOK || tok1.TokenType != "Bearer" || tok1.ExpiresIn != 3600 || tok1.AccessToken == "" || tok1.RefreshToken == "" {
		t.Fatalf("token exchange = %d %s", st, body)
	}

	// 5. OAuth access token works on /mcp (initialize + tools/call auth.me).
	init := postMCP(t, base, tok1.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
	if init.status != http.StatusOK || init.session == "" {
		t.Fatalf("OAuth /mcp initialize = %d session=%q body=%s", init.status, init.session, init.body)
	}
	me := postMCP(t, base, tok1.AccessToken, init.session, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "query", "arguments": map[string]any{"pipeline": "auth.me"}},
	})
	if me.status != http.StatusOK || !strings.Contains(me.body, "sales-bot") || strings.Contains(me.body, `"isError":true`) {
		t.Fatalf("OAuth /mcp auth.me = %d %s", me.status, me.body)
	}

	// 6. Same OAuth access token is rejected on /v1/ops/status and OAuth ops endpoints.
	if st := doGETWithBearer("/v1/ops/status", tok1.AccessToken); st != http.StatusUnauthorized && st != http.StatusForbidden {
		t.Fatalf("OAuth token on /v1/ops/status = %d, want 401/403", st)
	}
	if r := postRaw(t, base+"/v1/ops/oauth/grants", tok1.AccessToken, `{"user":"`+botUser.ID+`"}`); r.status != http.StatusUnauthorized {
		t.Fatalf("OAuth token on /v1/ops/oauth/grants = %d, want 401", r.status)
	}
	if st := doGETWithBearer("/v1/ops/users/"+botUser.ID+"/oauth/sessions", tok1.AccessToken); st != http.StatusUnauthorized {
		t.Fatalf("OAuth token on /v1/ops/users/.../oauth/sessions = %d, want 401", st)
	}

	// 7. Static tokens continue working for /mcp and ops.
	if st := doGETWithBearer("/v1/ops/status", adminToken); st != http.StatusOK {
		t.Fatalf("static admin token on /v1/ops/status = %d, want 200", st)
	}
	if st := doGETWithBearer("/v1/ops/status", botToken); st != http.StatusForbidden {
		t.Fatalf("static bot token on /v1/ops/status = %d, want 403", st)
	}
	if r := postMCP(t, base, adminToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusOK {
		t.Fatalf("static admin token on /mcp = %d %s", r.status, r.body)
	}
	if r := postMCP(t, base, botToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusOK {
		t.Fatalf("static bot token on /mcp = %d %s", r.status, r.body)
	}

	// 8. Refresh rotation succeeds; reusing old refresh token revokes the entire family.
	rotStatus, rotBody := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok1.RefreshToken}, "client_id": {client.ClientID}})
	var tok2 oauth.TokenResponse
	if err := json.Unmarshal([]byte(rotBody), &tok2); rotStatus != http.StatusOK || err != nil || tok2.AccessToken == "" || tok2.RefreshToken == "" {
		t.Fatalf("refresh rotation = %d %s", rotStatus, rotBody)
	}
	if r := postMCP(t, base, tok2.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusOK {
		t.Fatalf("rotated access token on /mcp = %d %s", r.status, r.body)
	}
	reuseStatus, reuseBody := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok1.RefreshToken}})
	if reuseStatus != http.StatusBadRequest || !strings.Contains(reuseBody, `"invalid_grant"`) {
		t.Fatalf("reused refresh token = %d %s, want 400 invalid_grant", reuseStatus, reuseBody)
	}
	if r := postMCP(t, base, tok2.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusUnauthorized {
		t.Fatalf("family access token after reuse = %d %s, want 401", r.status, r.body)
	}
	if st, body := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok2.RefreshToken}}); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_grant"`) {
		t.Fatalf("family refresh token after reuse = %d %s, want 400 invalid_grant", st, body)
	}

	// 9. Freezing user immediately invalidates OAuth access token; unfreezing restores access.
	if r := postMCP(t, base, tokNoRes.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusOK {
		t.Fatalf("tokNoRes before freeze = %d %s", r.status, r.body)
	}
	if st := doPOSTWithBearer("/v1/ops/users/"+botUser.ID+"/freeze", adminToken); st != http.StatusOK {
		t.Fatalf("freeze user = %d, want 200", st)
	}
	if r := postMCP(t, base, tokNoRes.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusUnauthorized {
		t.Fatalf("OAuth access token after freeze = %d %s, want 401", r.status, r.body)
	}
	if st := doPOSTWithBearer("/v1/ops/users/"+botUser.ID+"/unfreeze", adminToken); st != http.StatusOK {
		t.Fatalf("unfreeze user = %d, want 200", st)
	}
	if r := postMCP(t, base, tokNoRes.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusOK {
		t.Fatalf("OAuth access token after unfreeze = %d %s, want 200", r.status, r.body)
	}

	// 10. POST /oauth/revoke invalidates the access token and refresh token.
	if st, body := doForm(oauth.RevokePath, url.Values{"token": {tokNoRes.AccessToken}}); st != http.StatusOK {
		t.Fatalf("revoke access token = %d %s", st, body)
	}
	if r := postMCP(t, base, tokNoRes.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusUnauthorized {
		t.Fatalf("OAuth access token after revoke = %d %s, want 401", r.status, r.body)
	}
	if st, body := doForm(oauth.RevokePath, url.Values{"token": {tokNoRes.RefreshToken}, "token_type_hint": {"refresh_token"}}); st != http.StatusOK {
		t.Fatalf("revoke refresh token = %d %s", st, body)
	}
	if st, body := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokNoRes.RefreshToken}}); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_grant"`) {
		t.Fatalf("refresh after revoke = %d %s, want 400 invalid_grant", st, body)
	}

	// 11. Replaying an already-consumed authorization code revokes the issued token family.
	replayCode := authorizeAndGetCode(botUser.ID, publicURL+"/mcp")
	stReplay, tokReplay, bodyReplay := exchangeCode(replayCode, verifier, publicURL+"/mcp")
	if stReplay != http.StatusOK || tokReplay.AccessToken == "" || tokReplay.RefreshToken == "" {
		t.Fatalf("replayCode initial exchange = %d %s", stReplay, bodyReplay)
	}
	if r := postMCP(t, base, tokReplay.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusOK {
		t.Fatalf("tokReplay before auth code replay = %d %s", r.status, r.body)
	}
	if st, _, body := exchangeCode(replayCode, verifier, publicURL+"/mcp"); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_grant"`) {
		t.Fatalf("replayed auth code = %d %s, want 400 invalid_grant", st, body)
	}
	if r := postMCP(t, base, tokReplay.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusUnauthorized {
		t.Fatalf("tokReplay access token on /mcp after auth code replay = %d %s, want 401", r.status, r.body)
	}
	if st, body := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokReplay.RefreshToken}, "client_id": {client.ClientID}}); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_grant"`) {
		t.Fatalf("tokReplay refresh token after auth code replay = %d %s, want 400 invalid_grant", st, body)
	}

	// 12. Ops OAuth session listing and revocation immediately invalidate active tokens.
	sessCode := authorizeAndGetCode(botUser.ID, publicURL+"/mcp")
	stSess, tokSess, bodySess := exchangeCode(sessCode, verifier, publicURL+"/mcp")
	if stSess != http.StatusOK {
		t.Fatalf("sessCode exchange = %d %s", stSess, bodySess)
	}
	listReq, _ := http.NewRequest(http.MethodGet, base+"/v1/ops/users/"+botUser.ID+"/oauth/sessions", nil)
	listReq.Header.Set("Authorization", "Bearer "+adminToken)
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		t.Fatal(err)
	}
	listRaw, _ := io.ReadAll(listResp.Body)
	_ = listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list oauth sessions = %d %s", listResp.StatusCode, listRaw)
	}
	var listed struct {
		Sessions []auth.OAuthSessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(listRaw, &listed); err != nil || len(listed.Sessions) != 1 {
		t.Fatalf("listed sessions = %s (err=%v), want 1", listRaw, err)
	}
	delReq, _ := http.NewRequest(http.MethodDelete, base+"/v1/ops/users/"+botUser.ID+"/oauth/sessions/"+listed.Sessions[0].FamilyID, nil)
	delReq.Header.Set("Authorization", "Bearer "+adminToken)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete oauth session = %d, want 200", delResp.StatusCode)
	}
	if r := postMCP(t, base, tokSess.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); r.status != http.StatusUnauthorized {
		t.Fatalf("OAuth access token after ops session revoke = %d %s, want 401", r.status, r.body)
	}
	if st, body := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokSess.RefreshToken}, "client_id": {client.ClientID}}); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_grant"`) {
		t.Fatalf("OAuth refresh token after ops session revoke = %d %s, want 400 invalid_grant", st, body)
	}

	// 13. Admin user can obtain and refresh OAuth tokens for /mcp, yet /v1/ops/* strictly rejects them with 401.
	t.Run("AdminOAuthTokenAllowedOnMCPRejectedOnOps", func(t *testing.T) {
		adminCode := authorizeAndGetCode(adminUser.ID, publicURL+"/mcp")
		stAdmin, adminOAuthTok, bodyAdmin := exchangeCode(adminCode, verifier, publicURL+"/mcp")
		if stAdmin != http.StatusOK || adminOAuthTok.AccessToken == "" || adminOAuthTok.RefreshToken == "" {
			t.Fatalf("admin token exchange = %d %s", stAdmin, bodyAdmin)
		}

		// Works on /mcp (initialize + auth.me).
		adminInit := postMCP(t, base, adminOAuthTok.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
		if adminInit.status != http.StatusOK || adminInit.session == "" {
			t.Fatalf("admin OAuth /mcp initialize = %d session=%q body=%s", adminInit.status, adminInit.session, adminInit.body)
		}
		adminMe := postMCP(t, base, adminOAuthTok.AccessToken, adminInit.session, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "query", "arguments": map[string]any{"pipeline": "auth.me"}},
		})
		if adminMe.status != http.StatusOK || !strings.Contains(adminMe.body, "admin") || strings.Contains(adminMe.body, `"isError":true`) {
			t.Fatalf("admin OAuth /mcp auth.me = %d %s", adminMe.status, adminMe.body)
		}

		// Same admin OAuth access token must be rejected with 401 on /v1/ops/*.
		if st := doGETWithBearer("/v1/ops/status", adminOAuthTok.AccessToken); st != http.StatusUnauthorized {
			t.Fatalf("admin OAuth token on /v1/ops/status = %d, want 401", st)
		}
		if r := postRaw(t, base+"/v1/ops/oauth/grants", adminOAuthTok.AccessToken, `{"user":"`+botUser.ID+`"}`); r.status != http.StatusUnauthorized {
			t.Fatalf("admin OAuth token on /v1/ops/oauth/grants = %d, want 401", r.status)
		}
		if st := doGETWithBearer("/v1/ops/users/"+adminUser.ID+"/oauth/sessions", adminOAuthTok.AccessToken); st != http.StatusUnauthorized {
			t.Fatalf("admin OAuth token on /v1/ops/users/.../oauth/sessions = %d, want 401", st)
		}

		// Refresh rotation keeps /mcp working and /v1/ops/status rejecting with 401.
		refStatus, refBody := doForm(oauth.TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {adminOAuthTok.RefreshToken}, "client_id": {client.ClientID}})
		var adminOAuthTok2 oauth.TokenResponse
		if err := json.Unmarshal([]byte(refBody), &adminOAuthTok2); refStatus != http.StatusOK || err != nil || adminOAuthTok2.AccessToken == "" {
			t.Fatalf("admin refresh rotation = %d %s", refStatus, refBody)
		}
		adminInit2 := postMCP(t, base, adminOAuthTok2.AccessToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
		if adminInit2.status != http.StatusOK || adminInit2.session == "" {
			t.Fatalf("rotated admin OAuth /mcp initialize = %d session=%q body=%s", adminInit2.status, adminInit2.session, adminInit2.body)
		}
		adminMe2 := postMCP(t, base, adminOAuthTok2.AccessToken, adminInit2.session, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "query", "arguments": map[string]any{"pipeline": "auth.me"}},
		})
		if adminMe2.status != http.StatusOK || !strings.Contains(adminMe2.body, "admin") || strings.Contains(adminMe2.body, `"isError":true`) {
			t.Fatalf("rotated admin OAuth /mcp auth.me = %d %s", adminMe2.status, adminMe2.body)
		}
		if st := doGETWithBearer("/v1/ops/status", adminOAuthTok2.AccessToken); st != http.StatusUnauthorized {
			t.Fatalf("rotated admin OAuth token on /v1/ops/status = %d, want 401", st)
		}
	})
}

func TestGatewaySignedContextNoPlaintextTokenPersisted(t *testing.T) {
	const publicURL = "https://hbots.example.com"
	const redirectURI = "http://127.0.0.1:43211/cb"
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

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
		"async.wait.star": `pipeline(name = "async.wait", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    ev = ctx.wait_event(event = "sc.wake", match_key = inputs["key"], timeout = "10s")
    ctx.assert(ev != None, "event timed out")
    return {"woke": True, "actor": ctx.var("runner", "actor_id")}
def guard_2(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run_2(ctx, inputs, env):
    me = env.auth.me(token = ctx.secret("runner", "token"))
    return {"ok": True, "id": me["id"]}
`,
		"async.wake.star": `pipeline(name = "async.wake", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(event = "sc.wake", match_key = inputs["key"], payload = {"go": True})
`,
		"token.forward.star": `pipeline(name = "token.forward", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    me = ctx.query("auth.me", {}, secrets = ["token"])
    sub = ctx.command("async.wait", {"key": inputs["key"]}, secrets = ["token"])
    return {"me_id": me["id"], "child_run_id": sub["run_id"]}
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, "pipelines", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgYAML := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n    public_url: \"" + publicURL + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// Missing sign_key_file must fail loudly during config load / app.New.
	missingCfgPath := filepath.Join(dir, "missing-key.yaml")
	missingYAML := "workspace: .\nauth:\n  sign_key_file: ./keys/does-not-exist\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	if err := os.WriteFile(missingCfgPath, []byte(missingYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Load(missingCfgPath); err == nil {
		t.Fatal("expected app.Load to fail when sign_key_file is missing")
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
	client, err := authSvc.RegisterOAuthClient(auth.OAuthClient{ClientName: "SC Test", RedirectURIs: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	code, err := authSvc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            client.ClientID,
		UserID:              adminUser.ID,
		RedirectURI:         redirectURI,
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Resource:            publicURL + "/mcp",
		Scope:               "mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	oauthTok, err := authSvc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
		Code:             code,
		ClientID:         client.ClientID,
		RedirectURI:      redirectURI,
		CodeVerifier:     verifier,
		ExpectedResource: publicURL + "/mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := authSvc.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.ServeApp(ctx, cfg) }()
	base := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Start async runs with both static token and OAuth access token.
	staticStart := postREST(t, base+"/v1/command", adminToken, map[string]any{"pipeline": "async.wait", "inputs": map[string]any{"key": "k-static"}})
	if staticStart.status != http.StatusAccepted {
		t.Fatalf("static async start = %d %s", staticStart.status, staticStart.body)
	}
	oauthStart := postREST(t, base+"/v1/command", oauthTok.AccessToken, map[string]any{"pipeline": "async.wait", "inputs": map[string]any{"key": "k-oauth"}})
	if oauthStart.status != http.StatusAccepted {
		t.Fatalf("oauth async start = %d %s", oauthStart.status, oauthStart.body)
	}

	// Explicit secrets=["token"] forwarding to ctx.query and ctx.command works for both static and OAuth tokens.
	staticFwd := postREST(t, base+"/v1/command", adminToken, map[string]any{"pipeline": "token.forward", "inputs": map[string]any{"key": "k-fwd-static"}})
	if staticFwd.status != http.StatusOK || !strings.Contains(staticFwd.body, adminUser.ID) {
		t.Fatalf("static token.forward = %d %s", staticFwd.status, staticFwd.body)
	}
	oauthFwd := postREST(t, base+"/v1/command", oauthTok.AccessToken, map[string]any{"pipeline": "token.forward", "inputs": map[string]any{"key": "k-fwd-oauth"}})
	if oauthFwd.status != http.StatusOK || !strings.Contains(oauthFwd.body, adminUser.ID) {
		t.Fatalf("oauth token.forward = %d %s", oauthFwd.status, oauthFwd.body)
	}

	// Wait until all 4 event watches are persisted in workflows.db.
	wfDB, err := sql.Open("sqlite", cfg.Kernel.WorkflowsDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wfDB.Close() }()
	watchDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(watchDeadline) {
		var cnt int
		if err := wfDB.QueryRow(`SELECT COUNT(*) FROM event_watches`).Scan(&cnt); err == nil && cnt == 4 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify workflows.db contains signed_context and ZERO plaintext bearer/oauth tokens.
	assertDBNoSecret := func(dbPath, tableQuery, label string, secrets ...string) {
		t.Helper()
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		rows, err := db.Query(tableQuery)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var buf bytes.Buffer
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		decodePayloads := func(raw []byte) {
			buf.Write(raw)
			var obj map[string]any
			if json.Unmarshal(raw, &obj) != nil {
				return
			}
			var walk func(v any)
			walk = func(v any) {
				switch tv := v.(type) {
				case string:
					if dec, err := base64.StdEncoding.DecodeString(tv); err == nil && len(dec) > 0 {
						buf.Write(dec)
					}
				case []any:
					for _, item := range tv {
						walk(item)
					}
				case map[string]any:
					for _, item := range tv {
						walk(item)
					}
				}
			}
			walk(obj)
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				switch tv := v.(type) {
				case []byte:
					decodePayloads(tv)
				case string:
					decodePayloads([]byte(tv))
				}
			}
		}
		content := buf.String()
		for _, sec := range secrets {
			if strings.Contains(content, sec) {
				t.Fatalf("%s leaked plaintext token", label)
			}
		}
		if label == "workflows.attributes" && !strings.Contains(content, auth.SignedContextSecretKey) {
			t.Fatalf("expected workflows.db attributes to carry %q", auth.SignedContextSecretKey)
		}
	}
	assertDBNoSecret(cfg.Kernel.WorkflowsDBPath, `SELECT data FROM attributes`, "workflows.attributes", adminToken, oauthTok.AccessToken)
	assertDBNoSecret(cfg.Kernel.DBPath, `SELECT id, pipeline_name, actor_id, inputs, status, error FROM runs`, "botgate.runs", adminToken, oauthTok.AccessToken)

	// Wake all suspended workflows (direct and forwarded via secrets=["token"]).
	var staticRes, oauthRes struct {
		RunID string `json:"run_id"`
	}
	var staticFwdRes, oauthFwdRes struct {
		Output struct {
			ChildRunID string `json:"child_run_id"`
		} `json:"output"`
	}
	_ = json.Unmarshal([]byte(staticStart.body), &staticRes)
	_ = json.Unmarshal([]byte(oauthStart.body), &oauthRes)
	_ = json.Unmarshal([]byte(staticFwd.body), &staticFwdRes)
	_ = json.Unmarshal([]byte(oauthFwd.body), &oauthFwdRes)
	if staticFwdRes.Output.ChildRunID == "" || oauthFwdRes.Output.ChildRunID == "" {
		t.Fatalf("missing child_run_id: static=%s oauth=%s", staticFwd.body, oauthFwd.body)
	}
	for _, key := range []string{"k-static", "k-oauth", "k-fwd-static", "k-fwd-oauth"} {
		w := postREST(t, base+"/v1/command", adminToken, map[string]any{"pipeline": "async.wake", "inputs": map[string]any{"key": key}})
		if w.status != http.StatusOK {
			t.Fatalf("wake %s = %d %s", key, w.status, w.body)
		}
	}
	bgDB, err := sql.Open("sqlite", cfg.Kernel.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bgDB.Close() }()
	doneDeadline := time.Now().Add(5 * time.Second)
	for _, runID := range []string{staticRes.RunID, oauthRes.RunID, staticFwdRes.Output.ChildRunID, oauthFwdRes.Output.ChildRunID} {
		for {
			var status, errMsg string
			_ = bgDB.QueryRow(`SELECT status, error FROM runs WHERE id = ?`, runID).Scan(&status, &errMsg)
			if status == "completed" {
				break
			}
			if status == "failed" || time.Now().After(doneDeadline) {
				t.Fatalf("async run %s status=%q err=%q", runID, status, errMsg)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	// Re-check persisted DBs and raw files after completion.
	assertDBNoSecret(cfg.Kernel.WorkflowsDBPath, `SELECT data FROM attributes`, "workflows.attributes", adminToken, oauthTok.AccessToken)
	assertDBNoSecret(cfg.Kernel.DBPath, `SELECT id, pipeline_name, actor_id, inputs, status, error FROM runs`, "botgate.runs", adminToken, oauthTok.AccessToken)

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("gateway ServeApp: %v", err)
	}
	for _, path := range []string{cfg.Kernel.WorkflowsDBPath, cfg.Kernel.WorkflowsDBPath + "-wal", cfg.Kernel.DBPath, cfg.Kernel.DBPath + "-wal"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, tok := range []string{adminToken, oauthTok.AccessToken} {
			b64 := base64.StdEncoding.EncodeToString([]byte(tok))
			if bytes.Contains(raw, []byte(tok)) || bytes.Contains(raw, []byte(b64)) {
				t.Fatalf("raw DB file %s contained plaintext/base64 token", filepath.Base(path))
			}
		}
	}
}

type clockStepPlugin struct {
	nowUnixNano *atomic.Int64
}

func (p clockStepPlugin) Name() string { return "testclock" }
func (p clockStepPlugin) Register(r contract.Registrar) error {
	r.RegisterStep(clockAdvanceStep(p))
	return nil
}

type clockAdvanceStep struct {
	nowUnixNano *atomic.Int64
}

func (clockAdvanceStep) Type() string { return "testclock.advance" }
func (clockAdvanceStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}
}
func (s clockAdvanceStep) Execute(_ context.Context, spec contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	durStr, _ := spec.Config["by"].(string)
	d, err := time.ParseDuration(durStr)
	if err != nil {
		return nil, err
	}
	s.nowUnixNano.Add(int64(d))
	return map[string]any{"advanced": durStr}, nil
}

func TestSignedContextNestedPipelinesAfterExpiry(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"auth.me.star": `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"child.sync.star": `pipeline(name = "child.sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    me = env.auth.me(token = ctx.secret("runner", "token"))
    return {"id": me["id"], "actor": ctx.var("runner", "actor_id")}
`,
		"child.async.star": `pipeline(name = "child.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    me = env.auth.me(token = ctx.secret("runner", "token"))
    return {"id": me["id"]}
`,
		"parent.sync.star": `pipeline(name = "parent.sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    env.testclock.advance(by = "6m")
    me = ctx.query("auth.me", {}, secrets = ["token"])
    sc = ctx.command("child.sync", {}, secrets = ["token"])
    ac = ctx.command("child.async", {}, secrets = ["token"])
    return {"me_id": me["id"], "sync_id": sc["output"]["id"], "async_run_id": ac["run_id"]}
`,
		"parent.async.star": `pipeline(name = "parent.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    ev = ctx.wait_event(event = "nested.wake", match_key = inputs["key"], timeout = "10s")
    ctx.assert(ev != None, "timed out")
    me = ctx.query("auth.me", {}, secrets = ["token"])
    sc = ctx.command("child.sync", {}, secrets = ["token"])
    return {"me_id": me["id"], "sync_id": sc["output"]["id"]}
`,
		"wake.star": `pipeline(name = "nested.wake", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(event = "nested.wake", match_key = inputs["key"], payload = {"ok": True})
`,
		"unadmitted.parent.star": `pipeline(name = "unadmitted.parent", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return ctx.query("auth.me", {}, secrets = ["token"])
`,
		"spoof.sync.star": `pipeline(name = "spoof.sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    ctx.set_var(inputs.get("key", "actor_id"), inputs["actor"])
    if inputs.get("mode", "me") == "query":
        return ctx.query("auth.me", {}, secrets = ["token"])
    if inputs.get("mode") == "command":
        return ctx.command("child.sync", {}, secrets = ["token"])
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"spoof.async.star": `pipeline(name = "spoof.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    if inputs.get("spoof", False):
        ctx.set_var(inputs.get("key", "actor_id"), inputs["actor"])
    if inputs.get("mode", "me") == "query":
        return ctx.query("auth.me", {}, secrets = ["token"])
    if inputs.get("mode") == "command":
        return ctx.command("child.sync", {}, secrets = ["token"])
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(pipeDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var nowUnixNano atomic.Int64
	baseNow := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	nowUnixNano.Store(baseNow.UnixNano())
	signKey := make([]byte, 32)
	if _, err := rand.Read(signKey); err != nil {
		t.Fatal(err)
	}
	authSvc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(dir, "auth.db"),
		SignKey: signKey,
		Now:     func() time.Time { return time.Unix(0, nowUnixNano.Load()).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	staticTok, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}

	kernel, err := botgate.New(botgate.Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    pipeDir,
		WorkerName:      "test-nested-sc",
	}, botgate.WithPlugin(auth.NewPlugin(authSvc)), botgate.WithPlugin(clockStepPlugin{nowUnixNano: &nowUnixNano}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- kernel.Run(ctx) }()
	select {
	case <-kernel.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("kernel start timeout")
	}
	t.Cleanup(func() {
		cancel()
		if err := <-runDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("kernel.Run: %v", err)
		}
		_ = kernel.Close()
	})
	gate := kernel

	// 1. Sync parent passes guard, clock advances +6m inside run, then nested query/sync/async command
	// forwarding secrets=["token"] must all succeed.
	signed1, err := authSvc.ExchangeSignedContext(staticTok, "", false, auth.DefaultSignedContextTTL)
	if err != nil {
		t.Fatal(err)
	}
	secrets1 := map[string]string{
		auth.SignedContextSecretKey: signed1,
		"token":                     signed1,
	}
	resSync, err := gate.Command(ctx, botgate.ExecuteRequest{PipelineName: "parent.sync", Secrets: secrets1})
	if err != nil {
		t.Fatalf("parent.sync failed after +6m: %v", err)
	}
	if resSync.Output["me_id"] != admin.ID || resSync.Output["sync_id"] != admin.ID {
		t.Fatalf("parent.sync unexpected output: %#v", resSync.Output)
	}
	childAsyncRunID, _ := resSync.Output["async_run_id"].(string)
	if childAsyncRunID == "" {
		t.Fatalf("parent.sync missing child async_run_id: %#v", resSync.Output)
	}
	waitRunCompleted(t, filepath.Join(dir, "botgate.db"), childAsyncRunID)

	// 2. Async parent starts before expiry, clock advances +6m while suspended, wakes up,
	// then calls nested ctx.query("auth.me", secrets=["token"]) and ctx.command("child.sync", secrets=["token"]).
	signed2, err := authSvc.ExchangeSignedContext(staticTok, "", false, auth.DefaultSignedContextTTL)
	if err != nil {
		t.Fatal(err)
	}
	secrets2 := map[string]string{
		auth.SignedContextSecretKey: signed2,
		"token":                     signed2,
	}
	asyncStart, err := gate.Command(ctx, botgate.ExecuteRequest{
		PipelineName: "parent.async",
		Inputs:       map[string]any{"key": "k-nested-async"},
		Secrets:      secrets2,
	})
	if err != nil {
		t.Fatalf("parent.async start: %v", err)
	}
	wfDB, err := sql.Open("sqlite", filepath.Join(dir, "workflows.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wfDB.Close() }()
	watchDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(watchDeadline) {
		var cnt int
		if err := wfDB.QueryRow(`SELECT COUNT(*) FROM event_watches WHERE run_id = ?`, asyncStart.RunID).Scan(&cnt); err == nil && cnt == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Advance clock past 5-minute TTL before waking the suspended run.
	nowUnixNano.Add(int64(6 * time.Minute))
	if _, err := gate.Command(ctx, botgate.ExecuteRequest{PipelineName: "nested.wake", Inputs: map[string]any{"key": "k-nested-async"}}); err != nil {
		t.Fatalf("nested.wake: %v", err)
	}
	waitRunCompleted(t, filepath.Join(dir, "botgate.db"), asyncStart.RunID)

	// 3. Direct external requests with expired SignedContext (both keys and token-only) must still be rejected.
	for name, sec := range map[string]map[string]string{
		"both_keys":   secrets2,
		"signed_only": {auth.SignedContextSecretKey: signed2},
		"token_only":  {"token": signed2},
	} {
		if _, err := gate.Query(ctx, botgate.ExecuteRequest{PipelineName: "auth.me", Secrets: sec}); err == nil || !strings.Contains(err.Error(), auth.ErrExpiredSignedContext.Error()) {
			t.Fatalf("external expired query (%s) err = %v, want %q", name, err, auth.ErrExpiredSignedContext.Error())
		}
		if _, err := gate.Command(ctx, botgate.ExecuteRequest{PipelineName: "child.sync", Secrets: sec}); err == nil || !strings.Contains(err.Error(), auth.ErrExpiredSignedContext.Error()) {
			t.Fatalf("external expired command (%s) err = %v, want %q", name, err, auth.ErrExpiredSignedContext.Error())
		}
	}

	// 4. An unadmitted parent (no auth.verify) forwarding an expired SignedContext must still be rejected.
	if _, err := gate.Command(ctx, botgate.ExecuteRequest{PipelineName: "unadmitted.parent", Secrets: secrets2}); err == nil || !strings.Contains(err.Error(), auth.ErrExpiredSignedContext.Error()) {
		t.Fatalf("unadmitted parent expired signed context err = %v, want %q", err, auth.ErrExpiredSignedContext.Error())
	}

	// 5. Unadmitted sync pipelines attempting ctx.set_var("actor_id"/"runner.actor_id", admin.ID)
	// must be rejected and cannot revive an expired SignedContext in current or nested calls.
	for _, key := range []string{"actor_id", "runner.actor_id"} {
		for _, mode := range []string{"me", "query", "command"} {
			if _, err := gate.Command(ctx, botgate.ExecuteRequest{
				PipelineName: "spoof.sync",
				Inputs:       map[string]any{"key": key, "actor": admin.ID, "mode": mode},
				Secrets:      secrets2,
			}); err == nil || !strings.Contains(err.Error(), "reserved") {
				t.Fatalf("spoof.sync key=%s mode=%s err = %v, want reserved error", key, mode, err)
			}
		}
	}

	// 6. Unadmitted async pipelines cannot spoof actor_id or revive an expired SignedContext.
	for _, tc := range []struct {
		name  string
		spoof bool
		key   string
		mode  string
		want  string
	}{
		{name: "spoof_actor_id", spoof: true, key: "actor_id", mode: "me", want: "reserved"},
		{name: "spoof_runner_actor_id", spoof: true, key: "runner.actor_id", mode: "query", want: "reserved"},
		{name: "direct_me_expired", spoof: false, mode: "me", want: auth.ErrExpiredSignedContext.Error()},
		{name: "nested_query_expired", spoof: false, mode: "query", want: auth.ErrExpiredSignedContext.Error()},
		{name: "nested_command_expired", spoof: false, mode: "command", want: auth.ErrExpiredSignedContext.Error()},
	} {
		start, err := gate.Command(ctx, botgate.ExecuteRequest{
			PipelineName: "spoof.async",
			Inputs:       map[string]any{"spoof": tc.spoof, "key": tc.key, "actor": admin.ID, "mode": tc.mode},
			Secrets:      secrets2,
		})
		if err != nil {
			t.Fatalf("spoof.async (%s) start: %v", tc.name, err)
		}
		waitRunFailed(t, filepath.Join(dir, "botgate.db"), start.RunID, tc.want)
	}
}

func TestSignedContextAsyncResumeAfterKernelRestart(t *testing.T) {
	dir := t.TempDir()
	pipeDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"auth.me.star": `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"child.sync.star": `pipeline(name = "child.sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    me = env.auth.me(token = ctx.secret("runner", "token"))
    return {"id": me["id"]}
`,
		"parent.async.star": `pipeline(name = "parent.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True
def run(ctx, inputs, env):
    ev = ctx.wait_event(event = "restart.wake", match_key = inputs["key"], timeout = "10s")
    ctx.assert(ev != None, "timed out")
    direct = env.auth.me(token = ctx.secret("runner", "token"))
    me = ctx.query("auth.me", {}, secrets = ["token"])
    sc = ctx.command("child.sync", {}, secrets = ["token"])
    return {"direct_id": direct["id"], "me_id": me["id"], "sync_id": sc["output"]["id"]}
`,
		"wake.star": `pipeline(name = "restart.wake", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(event = "restart.wake", match_key = inputs["key"], payload = {"ok": True})
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(pipeDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var nowUnixNano atomic.Int64
	baseNow := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	nowUnixNano.Store(baseNow.UnixNano())
	signKey := make([]byte, 32)
	if _, err := rand.Read(signKey); err != nil {
		t.Fatal(err)
	}
	authSvc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(dir, "auth.db"),
		SignKey: signKey,
		Now:     func() time.Time { return time.Unix(0, nowUnixNano.Load()).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	staticTok, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := authSvc.ExchangeSignedContext(staticTok, "", false, auth.DefaultSignedContextTTL)
	if err != nil {
		t.Fatal(err)
	}
	boot := func() (*botgate.Instance, context.CancelFunc, <-chan error) {
		k, err := botgate.New(botgate.Config{
			DBPath:          filepath.Join(dir, "botgate.db"),
			WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
			PipelinesDir:    pipeDir,
			WorkerName:      "test-restart-sc",
		}, botgate.WithPlugin(auth.NewPlugin(authSvc)))
		if err != nil {
			t.Fatal(err)
		}
		kctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- k.Run(kctx) }()
		select {
		case <-k.Ready():
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("kernel start timeout")
		}
		return k, cancel, done
	}

	k1, cancel1, done1 := boot()
	start, err := k1.Command(context.Background(), botgate.ExecuteRequest{
		PipelineName: "parent.async",
		Inputs:       map[string]any{"key": "k-restart"},
		Secrets: map[string]string{
			auth.SignedContextSecretKey: signed,
			"token":                     signed,
		},
	})
	if err != nil {
		cancel1()
		t.Fatalf("parent.async start: %v", err)
	}
	wfDB, err := sql.Open("sqlite", filepath.Join(dir, "workflows.db"))
	if err != nil {
		cancel1()
		t.Fatal(err)
	}
	watchDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(watchDeadline) {
		var cnt int
		if err := wfDB.QueryRow(`SELECT COUNT(*) FROM event_watches WHERE run_id = ?`, start.RunID).Scan(&cnt); err == nil && cnt == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = wfDB.Close()
	cancel1()
	if err := <-done1; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("k1.Run: %v", err)
	}
	_ = k1.Close()

	// Advance clock past 5-minute TTL, reopen kernel, and wake the suspended run.
	nowUnixNano.Add(int64(6 * time.Minute))
	k2, cancel2, done2 := boot()
	defer func() {
		cancel2()
		if err := <-done2; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("k2.Run: %v", err)
		}
		_ = k2.Close()
	}()
	if _, err := k2.Command(context.Background(), botgate.ExecuteRequest{
		PipelineName: "restart.wake",
		Inputs:       map[string]any{"key": "k-restart"},
	}); err != nil {
		t.Fatalf("restart.wake: %v", err)
	}
	waitRunCompleted(t, filepath.Join(dir, "botgate.db"), start.RunID)
}

func waitRunFailed(t *testing.T, dbPath, runID, wantSubstr string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status, errMsg string
		_ = db.QueryRow(`SELECT status, error FROM runs WHERE id = ?`, runID).Scan(&status, &errMsg)
		if status == "failed" {
			if wantSubstr != "" && !strings.Contains(errMsg, wantSubstr) {
				t.Fatalf("run %s failed with err=%q, want substring %q", runID, errMsg, wantSubstr)
			}
			return
		}
		if status == "completed" || time.Now().After(deadline) {
			t.Fatalf("run %s status=%q err=%q, want failed containing %q", runID, status, errMsg, wantSubstr)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitRunCompleted(t *testing.T, dbPath, runID string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status, errMsg string
		_ = db.QueryRow(`SELECT status, error FROM runs WHERE id = ?`, runID).Scan(&status, &errMsg)
		if status == "completed" {
			return
		}
		if status == "failed" || time.Now().After(deadline) {
			t.Fatalf("run %s status=%q err=%q", runID, status, errMsg)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
