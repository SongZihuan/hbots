package gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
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
	// Pair endpoint on ops port continues working.
	opsPair := postRaw(t, "http://"+opsAddr+"/v1/ops/pair", "", `{"code":"invalid"}`)
	if opsPair.status != http.StatusUnauthorized {
		t.Fatalf("ops POST /v1/ops/pair = %d %s, want 401", opsPair.status, opsPair.body)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeAppWithOptions: %v", err)
	}
	store, err := oauth.OpenClientStore(cfg.Auth.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	got, err := store.GetClient(created.ClientID)
	if err != nil || got.ClientID != created.ClientID {
		t.Fatalf("GetClient after restart = %+v, err=%v", got, err)
	}
}
