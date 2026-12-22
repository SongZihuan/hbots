package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

func TestMCPAndRESTCoexist(t *testing.T) {
	base, adminToken, botToken := startGateway(t)

	health, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = health.Body.Close() }()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", health.StatusCode)
	}

	unauth := postMCP(t, base, "", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if unauth.status != http.StatusUnauthorized || !strings.Contains(unauth.body, "missing bearer token") {
		t.Fatalf("unauth initialize: %d %s", unauth.status, unauth.body)
	}
	bad := postMCP(t, base, "not-a-real-token", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if bad.status != http.StatusUnauthorized && bad.status != http.StatusForbidden {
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
	if !strings.Contains(adminTools, "githubflow.approve") || !strings.Contains(adminTools, "auth.me") {
		t.Fatalf("admin should see approve and auth.me: %s", adminTools)
	}

	botInit := postMCP(t, base, botToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	botTools := listTools(t, base, botToken, botInit.session)
	if strings.Contains(botTools, "githubflow.approve") {
		t.Fatalf("bot must not see githubflow.approve: %s", botTools)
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
		"params": map[string]any{"name": "cmd", "arguments": map[string]any{"pipeline": "githubflow.approve", "inputs": map[string]any{"flow_id": "x"}}},
	})
	if !strings.Contains(denied.body, `"isError":true`) {
		t.Fatalf("bot cmd approve should fail: %s", denied.body)
	}

	cmd := postMCP(t, base, adminToken, init.session, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": "cmd", "arguments": map[string]any{"pipeline": "notify.send", "inputs": map[string]any{"to": "sales-bot", "kind": "notice"}}},
	})
	if cmd.status != http.StatusOK || strings.Contains(cmd.body, `"isError":true`) {
		t.Fatalf("cmd notify.send: %s", cmd.body)
	}

	restBody, _ := json.Marshal(map[string]any{"pipeline": "auth.me"})
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/query", bytes.NewReader(restBody))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte("admin")) {
		t.Fatalf("REST query: %d %s", resp.StatusCode, raw)
	}

	sse := postMCPAccept(t, base, adminToken, init.session, "text/event-stream", map[string]any{"jsonrpc": "2.0", "id": 6, "method": "ping"})
	if sse.status != http.StatusOK || !strings.Contains(sse.contentType, "text/event-stream") || !strings.Contains(sse.body, "data:") {
		t.Fatalf("sse ping: %d %s %s", sse.status, sse.contentType, sse.body)
	}
}

type mcpResp struct {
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

func postMCP(t *testing.T, base, token, session string, payload map[string]any) mcpResp {
	t.Helper()
	return postMCPAccept(t, base, token, session, "application/json", payload)
}

func postMCPAccept(t *testing.T, base, token, session, accept string, payload map[string]any) mcpResp {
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
	return mcpResp{status: resp.StatusCode, body: string(body), session: resp.Header.Get("MCP-Session-Id"), contentType: resp.Header.Get("Content-Type")}
}

func startGateway(t *testing.T) (string, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	cfg, err := workspace.LoadWorkspaceConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	authDB, _ := cfg.PluginSpecOf("auth").Config["db_path"].(string)
	svc := authsvc.New(authDB)
	if err := svc.Open(); err != nil {
		t.Fatal(err)
	}
	adminToken, botToken := "admin-token-mcp", "bot-token-mcp"
	if err := svc.SeedIdentities(t.Context(), []*authsvc.Identity{
		{ID: "admin", Source: "local", ExternalID: "admin", Name: "Admin", Token: adminToken, Roles: []string{"admin", "ops-approver"}},
		{ID: "sales-bot", Source: "local", ExternalID: "sales-bot", Name: "Sales Bot", Token: botToken, Roles: []string{"bot", "sales"}},
	}); err != nil {
		t.Fatal(err)
	}
	_ = svc.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg.Server.HTTP.Addr = addr

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.Serve(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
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
