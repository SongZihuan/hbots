package main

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
)

func TestUserSecretPipelineValidateAndMCPLoop(t *testing.T) {
	dir, addr := writeAssemblyWorkspace(t)
	cfg := filepath.Join(dir, "config.yaml")

	paired, err := execute(t, "user", "pair-admin", "-c", cfg, "--name", "root")
	if err != nil {
		t.Fatalf("pair-admin: %v\n%s", err, paired)
	}
	adminToken := extractPlainToken(t, paired)
	if strings.Contains(paired, "plain-secret") {
		t.Fatal("pair-admin leaked unrelated secret")
	}

	listed, err := execute(t, "user", "list", "-c", cfg)
	if err != nil {
		t.Fatalf("user list: %v\n%s", err, listed)
	}
	if !strings.Contains(listed, "name=root") || strings.Contains(listed, adminToken) {
		t.Fatalf("user list = %s", listed)
	}
	adminID := fieldValue(t, listed, "id=")

	created, err := execute(t, "user", "create", "-c", cfg, "--name", "bot", "--role", "bot")
	if err != nil {
		t.Fatalf("user create: %v\n%s", err, created)
	}
	botID := fieldValue(t, created, "id=")
	issued, err := execute(t, "user", "issue-token", "-c", cfg, "--id", botID)
	if err != nil {
		t.Fatalf("issue-token: %v\n%s", err, issued)
	}
	botToken := extractPlainToken(t, issued)
	tokens, err := execute(t, "user", "list-tokens", "-c", cfg)
	if err != nil {
		t.Fatalf("list-tokens: %v\n%s", err, tokens)
	}
	if strings.Contains(tokens, adminToken) || strings.Contains(tokens, botToken) {
		t.Fatalf("list-tokens leaked plaintext:\n%s", tokens)
	}

	secretValue := "plain-secret-do-not-print"
	wrote, err := executeIn(t, secretValue+"\n", "secret", "set", "-c", cfg, "--name", "api_token")
	if err != nil {
		t.Fatalf("secret set: %v\n%s", err, wrote)
	}
	if strings.Contains(wrote, secretValue) {
		t.Fatalf("secret set printed plaintext:\n%s", wrote)
	}
	secretFile := filepath.Join(dir, "token.secret")
	if err := os.WriteFile(secretFile, []byte("file-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrote, err = execute(t, "secret", "set", "-c", cfg, "--name", "from_file", "--value-file", secretFile)
	if err != nil {
		t.Fatalf("secret set file: %v\n%s", err, wrote)
	}
	if strings.Contains(wrote, "file-secret-value") {
		t.Fatalf("secret set --value-file printed plaintext:\n%s", wrote)
	}
	names, err := execute(t, "secret", "list", "-c", cfg)
	if err != nil {
		t.Fatalf("secret list: %v\n%s", err, names)
	}
	if !strings.Contains(names, "api_token") || strings.Contains(names, secretValue) || strings.Contains(names, "file-secret-value") {
		t.Fatalf("secret list = %s", names)
	}

	pipes, err := execute(t, "pipeline", "list", "-c", cfg)
	if err != nil {
		t.Fatalf("pipeline list: %v\n%s", err, pipes)
	}
	if !strings.Contains(pipes, "name=auth.me") || !strings.Contains(pipes, "kind=query") {
		t.Fatalf("pipeline list = %s", pipes)
	}
	checked, err := execute(t, "pipeline", "check", "-c", cfg)
	if err != nil {
		t.Fatalf("pipeline check: %v\n%s", err, checked)
	}

	validated, err := execute(t, "validate", "-c", cfg)
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, validated)
	}
	if !strings.Contains(validated, "校验通过") {
		t.Fatalf("validate output = %s", validated)
	}

	cfgView, err := execute(t, "server", "config", "--home", dir, "-c", cfg)
	if err != nil {
		t.Fatalf("server config: %v\n%s", err, cfgView)
	}
	if strings.Contains(cfgView, secretValue) {
		t.Fatalf("server config leaked secret:\n%s", cfgView)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := newRootCmd()
	root.SetArgs([]string{"server", "start", "--foreground", "--home", dir, "-c", cfg})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	waitHTTP(t, "http://"+addr+"/healthz")

	deadline := time.Now().Add(5 * time.Second)
	var status string
	for time.Now().Before(deadline) {
		status, err = execute(t, "server", "status", "--home", dir)
		if err == nil && strings.Contains(status, `"state":"running"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(status, `"state":"running"`) {
		t.Fatalf("status = %s err=%v", status, err)
	}

	init := postMCP(t, "http://"+addr, adminToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if init.status != http.StatusOK || init.session == "" {
		t.Fatalf("initialize: %d %s", init.status, init.body)
	}
	query := postMCP(t, "http://"+addr, adminToken, init.session, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "query", "arguments": map[string]any{"pipeline": "auth.me"}},
	})
	if query.status != http.StatusOK || !strings.Contains(query.body, adminID) || strings.Contains(query.body, `"isError":true`) {
		t.Fatalf("mcp auth.me: %s", query.body)
	}
	fresh, err := execute(t, "user", "issue-token", "-c", cfg, "--id", adminID)
	if err != nil {
		t.Fatalf("issue-token while running: %v\n%s", err, fresh)
	}
	freshToken := extractPlainToken(t, fresh)
	live := postMCP(t, "http://"+addr, freshToken, "", map[string]any{"jsonrpc": "2.0", "id": 9, "method": "initialize", "params": map[string]any{}})
	if live.status != http.StatusOK {
		t.Fatalf("running server missed newly issued token: %d %s", live.status, live.body)
	}

	revokedID := fieldValue(t, tokens, "id=")
	if _, err := execute(t, "user", "revoke-token", "-c", cfg, "--id", revokedID); err != nil {
		t.Fatalf("revoke-token: %v", err)
	}
	if _, err := execute(t, "secret", "delete", "-c", cfg, "--name", "from_file"); err != nil {
		t.Fatalf("secret delete: %v", err)
	}

	if _, err := execute(t, "server", "stop", "--home", dir); err != nil {
		t.Fatalf("server stop: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}
	cancel()
}

func TestValidateAssemblyRejectsBadPipelineAndMissingKey(t *testing.T) {
	dir, _ := writeAssemblyWorkspace(t)
	if err := os.WriteFile(filepath.Join(dir, "pipelines", "broken.star"), []byte("def (\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "validate", "-c", dir)
	if err == nil {
		t.Fatalf("expected validate failure, got %s", out)
	}
	if err := os.Remove(filepath.Join(dir, "keys", "secret.master")); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, "validate", "-c", dir); err == nil {
		t.Fatal("expected missing key to fail validate")
	}
}

func TestValidateAcceptsDefaultedAssemblyConfig(t *testing.T) {
	dir, _ := writeAssemblyWorkspace(t)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "validate", "-c", dir)
	if err != nil {
		t.Fatalf("validate defaulted assembly config: %v\n%s", err, out)
	}
}

func TestSecretSetRequiresValueAndHidesErrors(t *testing.T) {
	dir, _ := writeAssemblyWorkspace(t)
	out, err := execute(t, "secret", "set", "-c", dir, "--name", "api_token")
	if err == nil {
		t.Fatalf("expected empty secret to fail, got %s", out)
	}
	if strings.Contains(out+err.Error(), "plain") {
		t.Fatalf("error leaked secret material: %v %s", err, out)
	}
}

func writeAssemblyWorkspace(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"data", "pipelines", "keys"} {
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o644); err != nil {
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
	return dir, addr
}

func extractPlainToken(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	token := strings.TrimSpace(lines[len(lines)-1])
	if token == "" || strings.Contains(token, " ") {
		t.Fatalf("no token in output:\n%s", out)
	}
	return token
}

func fieldValue(t *testing.T, out, prefix string) string {
	t.Helper()
	for _, field := range strings.Fields(out) {
		if strings.HasPrefix(field, prefix) {
			return strings.TrimPrefix(field, prefix)
		}
	}
	t.Fatalf("missing %s in %s", prefix, out)
	return ""
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", url)
}

type mcpResp struct {
	status  int
	body    string
	session string
}

func postMCP(t *testing.T, base, token, session string, payload map[string]any) mcpResp {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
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
	return mcpResp{status: resp.StatusCode, body: string(body), session: resp.Header.Get("MCP-Session-Id")}
}
