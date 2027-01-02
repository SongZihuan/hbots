package app_test

import (
	"bytes"
	"context"
	"errors"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

func TestGatewaySignedContextEndToEnd(t *testing.T) {
	const (
		publicURL   = "https://example.com"
		redirectURI = "https://client.example.com/cb"
		verifier    = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	)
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
	pipelines := map[string]string{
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
		"child.action.star": `pipeline(name = "child.action", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"child.probe.star": `pipeline(name = "child.probe", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    ctx.secret("runner", "token")
    return {"has_token": True, "n": inputs.get("n", 0)}
`,
		"parent.sync.star": `pipeline(name = "parent.sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.action", {"from": "parent.sync", "n": inputs.get("n", 0) + 1}, secrets = ["token"])
`,
		"child.mid.star": `pipeline(name = "child.mid", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.action", {"from": "child.mid", "n": inputs.get("n", 0)}, secrets = ["token"])
`,
		"parent.grand.star": `pipeline(name = "parent.grand", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.mid", {"from": "parent.grand", "n": inputs.get("n", 0) + 1}, secrets = ["token"])
`,
		"parent.async.star": `pipeline(name = "parent.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.action", {"from": "parent.async", "n": inputs.get("n", 0) + 1}, secrets = ["token"])
`,
		"parent.omit.star": `pipeline(name = "parent.omit", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.action", {"from": "parent.omit"})
`,
		"parent.forward.star": `pipeline(name = "parent.forward", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.probe", {"from": "parent.forward", "n": inputs.get("n", 0) + 1}, secrets = ["token"])
`,
		"parent.forward.async.star": `pipeline(name = "parent.forward.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.probe", {"from": "parent.forward.async", "n": inputs.get("n", 0) + 1}, secrets = ["token"])
`,
		"parent.omit.async.star": `pipeline(name = "parent.omit.async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return ctx.command("child.action", {"from": "parent.omit.async"})
`,
	}
	for name, body := range pipelines {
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
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	authSetup, err := auth.NewService(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey})
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := authSetup.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	staticToken, _, err := authSetup.IssueToken(adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Mint a real signed hbsc1: context with the server's signing key to test external rejection & fingerprint binding.
	forgedExternalSC, err := authSetup.SignPipelineContext(*adminUser, "auth.me", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSetup.VerifyPipelineContext(forgedExternalSC, "other.pipeline", nil); err == nil {
		t.Fatal("expected hbsc1: bound to auth.me to fail on other.pipeline")
	}
	if _, err := authSetup.VerifyPipelineContext(forgedExternalSC, "auth.me", map[string]any{"x": 1}); err == nil {
		t.Fatal("expected hbsc1: bound to nil inputs to fail on mutated inputs")
	}
	bigIntSC, err := authSetup.SignPipelineContext(*adminUser, "auth.me", map[string]any{"id": int64(9007199254740992)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSetup.VerifyPipelineContext(bigIntSC, "auth.me", map[string]any{"id": int64(9007199254740993)}); err == nil {
		t.Fatal("expected hbsc1: bound to 9007199254740992 to fail on 9007199254740993")
	}
	if err := authSetup.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.Server.HTTP.ShutdownTimeout = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- func() error { h, err := app.New(cfg); if err != nil { return err }; return h.Serve(ctx) }() }()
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

	base := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/healthz"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Obtain a real OAuth access token for adminUser via full DCR + grant + authorize + token flow.
	oauthToken := issueOAuthAccessToken(t, base, staticToken, adminUser.ID, publicURL, redirectURI, challenge, verifier)

	// 1. Static and OAuth tokens both work across /mcp, /v1/query, /v1/command.
	// Nested ctx.command without secrets cannot pass the child auth gate. Explicit secrets
	// forward the parent token unchanged; the child accepts it when the engine call chain
	// contains the ancestor the token was bound to.
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"static", staticToken},
		{"oauth", oauthToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			init := postMCP(t, base, tc.token, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
			if init.status != http.StatusOK || init.session == "" {
				t.Fatalf("/mcp init = %d %s", init.status, init.body)
			}
			meMCP := postMCP(t, base, tc.token, init.session, map[string]any{
				"jsonrpc": "2.0", "id": 2, "method": "tools/call",
				"params": map[string]any{"name": "query", "arguments": map[string]any{"pipeline": "auth.me"}},
			})
			if meMCP.status != http.StatusOK || !strings.Contains(meMCP.body, adminUser.ID) || strings.Contains(meMCP.body, `"isError":true`) {
				t.Fatalf("/mcp auth.me = %d %s", meMCP.status, meMCP.body)
			}
			qResp := postREST(t, base+"/v1/query", tc.token, map[string]any{"pipeline": "auth.me"})
			if qResp.status != http.StatusOK || !strings.Contains(qResp.body, adminUser.ID) {
				t.Fatalf("/v1/query auth.me = %d %s", qResp.status, qResp.body)
			}
			omitResp := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.omit"})
			if omitResp.status == http.StatusOK && strings.Contains(omitResp.body, `"completed"`) {
				t.Fatalf("/v1/command parent.omit succeeded without child token: %d %s", omitResp.status, omitResp.body)
			}
			syncResp := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.sync", "inputs": map[string]any{"n": 10}})
			if syncResp.status != http.StatusOK || !strings.Contains(syncResp.body, `"completed"`) || !strings.Contains(syncResp.body, adminUser.ID) {
				t.Fatalf("/v1/command parent.sync = %d %s", syncResp.status, syncResp.body)
			}
			grandResp := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.grand", "inputs": map[string]any{"n": 10}})
			if grandResp.status != http.StatusOK || !strings.Contains(grandResp.body, `"completed"`) || !strings.Contains(grandResp.body, adminUser.ID) {
				t.Fatalf("/v1/command parent.grand = %d %s", grandResp.status, grandResp.body)
			}
			forwardResp := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.forward", "inputs": map[string]any{"n": 10}})
			if forwardResp.status != http.StatusOK || !strings.Contains(forwardResp.body, `"completed"`) || !strings.Contains(forwardResp.body, `"has_token":true`) {
				t.Fatalf("/v1/command parent.forward = %d %s", forwardResp.status, forwardResp.body)
			}
			asyncResp := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.forward.async", "inputs": map[string]any{"n": 20}})
			if asyncResp.status != http.StatusAccepted {
				t.Fatalf("/v1/command parent.forward.async = %d %s", asyncResp.status, asyncResp.body)
			}
			asyncOmit := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.omit.async"})
			if asyncOmit.status != http.StatusAccepted {
				t.Fatalf("/v1/command parent.omit.async = %d %s", asyncOmit.status, asyncOmit.body)
			}
			asyncAuth := postREST(t, base+"/v1/command", tc.token, map[string]any{"pipeline": "parent.async", "inputs": map[string]any{"n": 20}})
			if asyncAuth.status != http.StatusAccepted {
				t.Fatalf("/v1/command parent.async = %d %s", asyncAuth.status, asyncAuth.body)
			}
		})
	}

	// 1b. Large integers (>2^53) stay exact across nested calls that verify the forwarded parent token.
	t.Run("large_int_end_to_end", func(t *testing.T) {
		init := postMCP(t, base, staticToken, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
		if init.status != http.StatusOK || init.session == "" {
			t.Fatalf("/mcp init = %d %s", init.status, init.body)
		}
		req, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cmd","arguments":{"pipeline":"parent.sync","inputs":{"n":9007199254740993}}}}`))
		req.Header.Set("Authorization", "Bearer "+staticToken)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("MCP-Session-Id", init.session)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"isError":true`) || !strings.Contains(string(body), `\"completed\"`) {
			t.Fatalf("/mcp parent.sync large int = %d %s", resp.StatusCode, body)
		}
		syncBig := postRaw(t, base+"/v1/command", staticToken, `{"pipeline":"parent.sync","inputs":{"n":9007199254740993}}`)
		if syncBig.status != http.StatusOK || !strings.Contains(syncBig.body, `"completed"`) {
			t.Fatalf("/v1/command parent.sync large int = %d %s", syncBig.status, syncBig.body)
		}
		asyncBig := postRaw(t, base+"/v1/command", staticToken, `{"pipeline":"parent.async","inputs":{"n":9007199254740993}}`)
		if asyncBig.status != http.StatusAccepted {
			t.Fatalf("/v1/command parent.async large int = %d %s", asyncBig.status, asyncBig.body)
		}
	})

	// 2. Async nested calls: omitted secrets fail closed; explicit secrets let the child
	// verify the parent-bound token through the engine call chain, and record the admin actor.
	db, err := sql.Open("sqlite", cfg.Kernel.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	waitDeadline := time.Now().Add(10 * time.Second)
	for {
		var asyncCompleted, omitFailed, childActionCompleted, bigIntChildCompleted int
		_ = db.QueryRow(`SELECT COUNT(*) FROM runs WHERE pipeline_name = 'parent.async' AND status = 'completed' AND actor_id = ?`, adminUser.ID).Scan(&asyncCompleted)
		_ = db.QueryRow(`SELECT COUNT(*) FROM runs WHERE pipeline_name = 'parent.omit.async' AND status = 'failed'`).Scan(&omitFailed)
		_ = db.QueryRow(`SELECT COUNT(*) FROM runs WHERE pipeline_name = 'child.action' AND status = 'completed'`).Scan(&childActionCompleted)
		_ = db.QueryRow(`SELECT COUNT(*) FROM runs WHERE pipeline_name = 'child.action' AND status = 'completed' AND inputs LIKE '%9007199254740994%'`).Scan(&bigIntChildCompleted)
		if asyncCompleted >= 3 && omitFailed >= 2 && childActionCompleted >= 9 && bigIntChildCompleted >= 1 {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("timed out waiting for runs: parent.async=%d omit.async_failed=%d child.action=%d bigIntChild=%d", asyncCompleted, omitFailed, childActionCompleted, bigIntChildCompleted)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 3. Raw SQLite bytes and decoded go-workflows attribute payloads must never contain plaintext tokens,
	// and decoded workflows.db attributes must contain hbsc1:.
	for _, p := range []string{cfg.Kernel.WorkflowsDBPath, cfg.Kernel.WorkflowsDBPath + "-wal", cfg.Kernel.DBPath, cfg.Kernel.DBPath + "-wal"} {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if bytes.Contains(raw, []byte(staticToken)) {
			t.Fatalf("plaintext static token leaked into %s", filepath.Base(p))
		}
		if bytes.Contains(raw, []byte(oauthToken)) {
			t.Fatalf("plaintext OAuth token leaked into %s", filepath.Base(p))
		}
	}
	wfDB, err := sql.Open("sqlite", cfg.Kernel.WorkflowsDBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wfDB.Close() })
	rows, err := wfDB.Query(`SELECT data FROM attributes`)
	if err != nil {
		t.Fatal(err)
	}
	foundSignedContextInWorkflows := false
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		decoded := expandBase64JSON(data)
		if strings.Contains(decoded, staticToken) {
			_ = rows.Close()
			t.Fatal("plaintext static token leaked into decoded workflows.db attributes")
		}
		if strings.Contains(decoded, oauthToken) {
			_ = rows.Close()
			t.Fatal("plaintext OAuth token leaked into decoded workflows.db attributes")
		}
		if strings.Contains(decoded, auth.SignedContextPrefix) {
			foundSignedContextInWorkflows = true
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !foundSignedContextInWorkflows {
		t.Fatal("expected decoded workflows.db attributes to contain hbsc1: signed context")
	}

	// 4. External requests carrying a genuinely valid hbsc1: must be rejected with 401,
	// including a parent-bound token presented directly to the child pipeline.
	parentBoundSC := forgedExternalSC
	_ = parentBoundSC
	reqChild, _ := http.NewRequest(http.MethodPost, base+"/v1/command", strings.NewReader(`{"pipeline":"child.action","inputs":{"from":"external"}}`))
	reqChild.Header.Set("Authorization", "Bearer "+forgedExternalSC)
	respChild, err := http.DefaultClient.Do(reqChild)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, respChild.Body)
	_ = respChild.Body.Close()
	if respChild.StatusCode != http.StatusUnauthorized {
		t.Fatalf("external child.action with parent hbsc1 = %d, want 401", respChild.StatusCode)
	}
	wantInvalidWWW := `Bearer realm="mcp", resource_metadata="` + publicURL + `/.well-known/oauth-protected-resource/mcp", scope="mcp", error="invalid_token"`
	for _, target := range []struct {
		url, authHdr string
	}{
		{base + "/mcp", "Bearer " + forgedExternalSC},
		{base + "/mcp?token=" + url.QueryEscape(forgedExternalSC), ""},
	} {
		req, _ := http.NewRequest(http.MethodPost, target.url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		if target.authHdr != "" {
			req.Header.Set("Authorization", target.authHdr)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != wantInvalidWWW {
			t.Fatalf("%s hbsc1 = %d WWW=%q, want 401 %q", target.url, resp.StatusCode, resp.Header.Get("WWW-Authenticate"), wantInvalidWWW)
		}
	}
	for _, target := range []struct {
		url, authHdr string
	}{
		{base + "/v1/command", "Bearer " + forgedExternalSC},
		{base + "/v1/command?token=" + url.QueryEscape(forgedExternalSC), ""},
		{base + "/v1/query", "Bearer " + forgedExternalSC},
		{base + "/v1/query?token=" + url.QueryEscape(forgedExternalSC), ""},
	} {
		req, _ := http.NewRequest(http.MethodPost, target.url, strings.NewReader(`{"pipeline":"auth.me"}`))
		if target.authHdr != "" {
			req.Header.Set("Authorization", target.authHdr)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s hbsc1 = %d, want 401", target.url, resp.StatusCode)
		}
	}

	// 5. /v1/ops/* strictly accepts static admin token and rejects both hbsc1: and OAuth token.
	for _, tc := range []struct {
		name, token string
		want        int
	}{
		{"static admin", staticToken, http.StatusOK},
		{"hbsc1", forgedExternalSC, http.StatusUnauthorized},
		{"oauth admin", oauthToken, http.StatusUnauthorized},
	} {
		req, _ := http.NewRequest(http.MethodGet, base+"/v1/ops/status", nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("/v1/ops/status (%s) = %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}
}

func issueOAuthAccessToken(t *testing.T, base, adminToken, userID, publicURL, redirectURI, challenge, verifier string) string {
	t.Helper()
	reg := postRaw(t, base+oauth.RegistrationPath, "", `{"client_name":"E2E","redirect_uris":["`+redirectURI+`"],"grant_types":["authorization_code","refresh_token"]}`)
	if reg.status != http.StatusCreated {
		t.Fatalf("DCR = %d %s", reg.status, reg.body)
	}
	var client oauth.Client
	if err := json.Unmarshal([]byte(reg.body), &client); err != nil {
		t.Fatal(err)
	}
	grantResp := postRaw(t, base+"/v1/ops/oauth/grants", adminToken, `{"user":"`+userID+`"}`)
	if grantResp.status != http.StatusCreated {
		t.Fatalf("grant = %d %s", grantResp.status, grantResp.body)
	}
	var grant auth.OAuthGrant
	if err := json.Unmarshal([]byte(grantResp.body), &grant); err != nil {
		t.Fatal(err)
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {client.ClientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {publicURL + "/mcp"},
		"scope":                 {"mcp"},
		"state":                 {"s1"},
	}
	getResp, err := http.Get(base + oauth.AuthorizePath + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	getBody, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	var csrfCookie *http.Cookie
	for _, c := range getResp.Cookies() {
		if c.Name == "hbots_oauth_csrf" {
			csrfCookie = c
		}
	}
	m := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`).FindStringSubmatch(string(getBody))
	if csrfCookie == nil || len(m) != 2 {
		t.Fatalf("missing CSRF cookie/field")
	}
	form := url.Values{
		"client_id":             {client.ClientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {publicURL + "/mcp"},
		"scope":                 {"mcp"},
		"state":                 {"s1"},
		"csrf_token":            {m[1]},
		"grant_code":            {grant.Code},
		"action":                {"approve"},
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodPost, base+oauth.AuthorizePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	postResp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, postResp.Body)
	_ = postResp.Body.Close()
	loc, err := url.Parse(postResp.Header.Get("Location"))
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatalf("authorize redirect = %d loc=%q err=%v", postResp.StatusCode, postResp.Header.Get("Location"), err)
	}
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {loc.Query().Get("code")},
		"client_id":     {client.ClientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
		"resource":      {publicURL + "/mcp"},
	}
	tokResp, err := http.PostForm(base+oauth.TokenPath, tokForm)
	if err != nil {
		t.Fatal(err)
	}
	tokBody, _ := io.ReadAll(tokResp.Body)
	_ = tokResp.Body.Close()
	var tok oauth.TokenResponse
	if tokResp.StatusCode != http.StatusOK || json.Unmarshal(tokBody, &tok) != nil || tok.AccessToken == "" {
		t.Fatalf("token exchange = %d %s", tokResp.StatusCode, tokBody)
	}
	return tok.AccessToken
}

func expandBase64JSON(raw []byte) string {
	var buf strings.Builder
	buf.Write(raw)
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return buf.String()
	}
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for _, val := range t {
				walk(val)
			}
		case []any:
			for _, val := range t {
				walk(val)
			}
		case string:
			if dec, err := base64.StdEncoding.DecodeString(t); err == nil && len(dec) > 0 && (dec[0] == '{' || dec[0] == '[' || dec[0] == '"') {
				buf.WriteByte('\n')
				buf.Write(dec)
			}
		}
	}
	walk(v)
	return buf.String()
}
