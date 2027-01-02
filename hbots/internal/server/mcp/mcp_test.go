package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/server/mcp"
)

type stubExchanger struct {
	signed    string
	err       error
	calls     []string
	lastPlain string
}

func (s *stubExchanger) AuthenticateExternalToken(plain, _ string) (*auth.User, error) {
	s.lastPlain = plain
	if s.err != nil {
		return nil, s.err
	}
	if auth.IsSignedContext(plain) {
		return nil, auth.ErrUnauthorized
	}
	return &auth.User{ID: "u1", Name: "root", Status: "active", Roles: []string{"admin"}}, nil
}

func (s *stubExchanger) SignPipelineContext(_ auth.User, pipeline string, inputs map[string]any) (string, error) {
	raw, _ := json.Marshal(inputs)
	s.calls = append(s.calls, pipeline+":"+string(raw))
	if s.signed != "" {
		return s.signed, nil
	}
	return "hbsc1:" + pipeline, nil
}

type fakeGate struct {
	authErr    error
	lastSecret string
	called     bool
}

func (f *fakeGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	f.called = true
	f.lastSecret = req.Secrets["token"]
	switch req.PipelineName {
	case "auth.me":
		if f.authErr != nil {
			return nil, f.authErr
		}
		return &botgate.ExecuteResult{Output: map[string]any{}}, nil
	case "pipeline.list":
		return &botgate.ExecuteResult{Output: map[string]any{"pipelines": []any{
			map[string]any{"name": "pub.query", "kind": "query"},
			map[string]any{"name": "admin.only", "kind": "command"},
		}}}, nil
	default:
		return &botgate.ExecuteResult{Output: map[string]any{}}, nil
	}
}

func (f *fakeGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	f.called = true
	f.lastSecret = req.Secrets["token"]
	if req.PipelineName == "admin.only" {
		return nil, errors.New("guard denied: role admin required")
	}
	return &botgate.ExecuteResult{Output: map[string]any{}}, nil
}

func rpc(t *testing.T, h *mcp.Handler, session, body string) map[string]any {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer tok")
	r.Header.Set("Accept", "application/json")
	if session != "" {
		r.Header.Set("MCP-Session-Id", session)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if sid := w.Header().Get("MCP-Session-Id"); sid != "" {
		return map[string]any{"session": sid}
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return out
}

func TestToolsListReportsPipelinesByKind(t *testing.T) {
	ex := &stubExchanger{}
	h := mcp.New(&fakeGate{}, mcp.WithTokenExchanger(ex))
	sid := rpc(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)["session"].(string)
	out := rpc(t, h, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	enums := map[string][]any{}
	for _, tool := range tools {
		m := tool.(map[string]any)
		props := m["inputSchema"].(map[string]any)["properties"].(map[string]any)
		enums[m["name"].(string)] = props["pipeline"].(map[string]any)["enum"].([]any)
	}
	if len(enums["query"]) != 1 || enums["query"][0] != "pub.query" {
		t.Fatalf("query enum = %v", enums["query"])
	}
	if len(enums["cmd"]) != 1 || enums["cmd"][0] != "admin.only" {
		t.Fatalf("cmd enum = %v", enums["cmd"])
	}
	if strings.Join(ex.calls, ",") != "auth.me:null,auth.me:null,pipeline.list:null" {
		t.Fatalf("unexpected signing calls: %v", ex.calls)
	}
}

func TestToolsCallDeferredToGuard(t *testing.T) {
	ex := &stubExchanger{}
	h := mcp.New(&fakeGate{}, mcp.WithTokenExchanger(ex))
	sid := rpc(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)["session"].(string)
	out := rpc(t, h, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cmd","arguments":{"pipeline":"admin.only","inputs":{"x":1}}}}`)
	res := out["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("expected isError, got %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "guard denied") {
		t.Fatalf("expected guard denial, got %q", text)
	}
	if got := ex.calls[len(ex.calls)-1]; got != `admin.only:{"x":1}` {
		t.Fatalf("last signed call = %q, want admin.only:{\"x\":1}", got)
	}
}

func TestBearerTokenSchemeCaseInsensitive(t *testing.T) {
	tests := []struct {
		hdr  string
		want string // 空串表示应视为缺少令牌（401 且不调用 exchanger）
	}{
		{"Bearer tok-1", "tok-1"},
		{"bearer tok-2", "tok-2"},
		{"BEARER tok-3", "tok-3"},
		{"BeArEr\t tok-4 ", "tok-4"},
		{"Bearer", ""},
		{"bearer   ", ""},
		{"Bearertok", "Bearertok"},
	}
	for _, tc := range tests {
		ex := &stubExchanger{}
		h := mcp.New(&fakeGate{}, mcp.WithTokenExchanger(ex))
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		r.Header.Set("Authorization", tc.hdr)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if tc.want == "" {
			if w.Code != http.StatusUnauthorized || ex.lastPlain != "" {
				t.Fatalf("header %q: status=%d exchanged=%q, want 401 without exchange", tc.hdr, w.Code, ex.lastPlain)
			}
			continue
		}
		if ex.lastPlain != tc.want {
			t.Fatalf("header %q: exchanged token = %q, want %q", tc.hdr, ex.lastPlain, tc.want)
		}
	}
}

func TestMissingTokenReturnsWWWAuthenticate(t *testing.T) {
	const wantPublic = `Bearer realm="mcp", resource_metadata="https://example.com/.well-known/oauth-protected-resource/mcp", scope="mcp"`
	h := mcp.New(&fakeGate{}, mcp.WithPublicURL("https://example.com"))
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		r := httptest.NewRequest(method, "/mcp", nil)
		r.Host = "internal.local:8080"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want 401", method, w.Code)
		}
		if got := w.Header().Get("WWW-Authenticate"); got != wantPublic {
			t.Fatalf("%s WWW-Authenticate = %q, want %q", method, got, wantPublic)
		}
	}

	hDerived := mcp.New(&fakeGate{})
	rLoop := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rLoop.Host = "127.0.0.1:8080"
	rLoop.RemoteAddr = "127.0.0.1:54321"
	rLoop.Header.Set("X-Forwarded-Proto", "https")
	rLoop.Header.Set("X-Forwarded-Host", "proxy.example.com")
	wLoop := httptest.NewRecorder()
	hDerived.ServeHTTP(wLoop, rLoop)
	const wantLoop = `Bearer realm="mcp", resource_metadata="https://proxy.example.com/.well-known/oauth-protected-resource/mcp", scope="mcp"`
	if wLoop.Code != http.StatusUnauthorized || wLoop.Header().Get("WWW-Authenticate") != wantLoop {
		t.Fatalf("loopback 401 = %d %q, want %q", wLoop.Code, wLoop.Header().Get("WWW-Authenticate"), wantLoop)
	}

	rRemote := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rRemote.Host = "example.com:8080"
	rRemote.RemoteAddr = "192.0.2.1:54321"
	rRemote.Header.Set("X-Forwarded-Proto", "https")
	rRemote.Header.Set("X-Forwarded-Host", "evil.example.com")
	wRemote := httptest.NewRecorder()
	hDerived.ServeHTTP(wRemote, rRemote)
	const wantRemote = `Bearer realm="mcp", resource_metadata="http://example.com:8080/.well-known/oauth-protected-resource/mcp", scope="mcp"`
	if wRemote.Code != http.StatusUnauthorized || wRemote.Header().Get("WWW-Authenticate") != wantRemote {
		t.Fatalf("remote 401 = %d %q, want %q", wRemote.Code, wRemote.Header().Get("WWW-Authenticate"), wantRemote)
	}
}

func TestInvalidTokenAndForbiddenWWWAuthenticate(t *testing.T) {
	const wantInvalid = `Bearer realm="mcp", resource_metadata="https://example.com/.well-known/oauth-protected-resource/mcp", scope="mcp", error="invalid_token"`
	tests := []struct {
		name     string
		err      error
		wantCode int
		wantWWW  string
	}{
		{
			name:     "ErrUnauthorized",
			err:      botgate.ErrUnauthorized,
			wantCode: http.StatusUnauthorized,
			wantWWW:  wantInvalid,
		},
		{
			name:     "ErrGuardDenied unauthorized",
			err:      fmt.Errorf("%w: stage %q: unauthorized", botgate.ErrGuardDenied, "guard"),
			wantCode: http.StatusUnauthorized,
			wantWWW:  wantInvalid,
		},
		{
			name:     "ErrGuardDenied token is required",
			err:      fmt.Errorf("%w: stage %q: token is required", botgate.ErrGuardDenied, "guard"),
			wantCode: http.StatusUnauthorized,
			wantWWW:  wantInvalid,
		},
		{
			name:     "ErrGuardDenied wrapping ErrUnauthorized",
			err:      fmt.Errorf("%w: %w", botgate.ErrGuardDenied, botgate.ErrUnauthorized),
			wantCode: http.StatusUnauthorized,
			wantWWW:  wantInvalid,
		},
		{
			name:     "ErrForbidden",
			err:      botgate.ErrForbidden,
			wantCode: http.StatusForbidden,
			wantWWW:  "",
		},
		{
			name:     "bare ErrGuardDenied",
			err:      botgate.ErrGuardDenied,
			wantCode: http.StatusForbidden,
			wantWWW:  "",
		},
		{
			name:     "ErrGuardDenied lacks role",
			err:      fmt.Errorf("%w: stage %q: identity %q lacks role %q", botgate.ErrGuardDenied, "guard", "usr_1", "admin"),
			wantCode: http.StatusForbidden,
			wantWWW:  "",
		},
		{
			name:     "ErrGuardDenied not in allowed list",
			err:      fmt.Errorf("%w: stage %q: identity %q is not in allowed list", botgate.ErrGuardDenied, "guard", "usr_1"),
			wantCode: http.StatusForbidden,
			wantWWW:  "",
		},
		{
			name:     "ErrGuardDenied lacks role with unauthorized identity",
			err:      fmt.Errorf("%w: stage %q: identity %q lacks role %q", botgate.ErrGuardDenied, "guard", "unauthorized", "admin"),
			wantCode: http.StatusForbidden,
			wantWWW:  "",
		},
		{
			name:     "ErrNotFound",
			err:      fmt.Errorf("%w: pipeline %q", botgate.ErrNotFound, "auth.me"),
			wantCode: http.StatusUnauthorized,
			wantWWW:  "",
		},
		{
			name:     "internal error",
			err:      errors.New("internal store error"),
			wantCode: http.StatusUnauthorized,
			wantWWW:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := mcp.New(&fakeGate{authErr: tc.err}, mcp.WithPublicURL("https://example.com"), mcp.WithTokenExchanger(&stubExchanger{}))
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
			req.Header.Set("Authorization", "Bearer tok")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			gotWWW := rec.Header().Get("WWW-Authenticate")
			if gotWWW != tc.wantWWW {
				t.Fatalf("WWW-Authenticate = %q, want %q", gotWWW, tc.wantWWW)
			}
			if tc.wantWWW == "" && strings.Contains(gotWWW, "invalid_token") {
				t.Fatalf("unexpected invalid_token in WWW-Authenticate: %q", gotWWW)
			}
		})
	}
}

func TestStaticBearerAndQueryTokenCompatibility(t *testing.T) {
	g := &fakeGate{}
	h := mcp.New(g, mcp.WithPublicURL("https://example.com"), mcp.WithTokenExchanger(&stubExchanger{signed: "hbsc1:ok"}))

	// Valid Authorization: Bearer token
	rBearer := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	rBearer.Header.Set("Authorization", "Bearer static-tok")
	wBearer := httptest.NewRecorder()
	h.ServeHTTP(wBearer, rBearer)
	if wBearer.Code != http.StatusOK || wBearer.Header().Get("MCP-Session-Id") == "" {
		t.Fatalf("bearer init = %d session=%q body=%s", wBearer.Code, wBearer.Header().Get("MCP-Session-Id"), wBearer.Body.String())
	}

	// Valid ?token= query parameter
	rQuery := httptest.NewRequest(http.MethodPost, "/mcp?token=query-tok", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	wQuery := httptest.NewRecorder()
	h.ServeHTTP(wQuery, rQuery)
	sid := wQuery.Header().Get("MCP-Session-Id")
	if wQuery.Code != http.StatusOK || sid == "" {
		t.Fatalf("query token init = %d session=%q body=%s", wQuery.Code, sid, wQuery.Body.String())
	}

	rPing := httptest.NewRequest(http.MethodPost, "/mcp?token=query-tok", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	rPing.Header.Set("MCP-Session-Id", sid)
	wPing := httptest.NewRecorder()
	h.ServeHTTP(wPing, rPing)
	if wPing.Code != http.StatusOK || !strings.Contains(wPing.Body.String(), `"result":{}`) {
		t.Fatalf("query token ping = %d body=%s", wPing.Code, wPing.Body.String())
	}
	if g.lastSecret != "hbsc1:ok" {
		t.Fatalf("gate received secret %q, want hbsc1:ok", g.lastSecret)
	}
}

func TestMCPRejectsExternalSignedContextAndInvalidToken(t *testing.T) {
	const wantInvalid = `Bearer realm="mcp", resource_metadata="https://example.com/.well-known/oauth-protected-resource/mcp", scope="mcp", error="invalid_token"`
	for _, tc := range []struct {
		name    string
		hdr     string
		query   string
		ex      mcp.TokenExchanger
		wantWWW string
	}{
		{"bearer hbsc1", "Bearer hbsc1:forged", "", &stubExchanger{}, wantInvalid},
		{"query hbsc1", "", "?token=hbsc1:forged", &stubExchanger{}, wantInvalid},
		{"invalid token", "Bearer bad", "", &stubExchanger{err: auth.ErrUnauthorized}, wantInvalid},
		{"nil exchanger", "Bearer tok", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &fakeGate{}
			h := mcp.New(g, mcp.WithPublicURL("https://example.com"), mcp.WithTokenExchanger(tc.ex))
			req := httptest.NewRequest(http.MethodPost, "/mcp"+tc.query, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
			if tc.hdr != "" {
				req.Header.Set("Authorization", tc.hdr)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized || g.called {
				t.Fatalf("status=%d called=%v body=%s, want 401 and gate not called", rec.Code, g.called, rec.Body.String())
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != tc.wantWWW {
				t.Fatalf("WWW-Authenticate = %q, want %q", got, tc.wantWWW)
			}
		})
	}
}

type captureExchanger struct {
	lastPipe string
	lastIn   map[string]any
	inner    mcp.TokenExchanger
}

func (c *captureExchanger) AuthenticateExternalToken(plain, oauthPublicURL string) (*auth.User, error) {
	return c.inner.AuthenticateExternalToken(plain, oauthPublicURL)
}

func (c *captureExchanger) SignPipelineContext(user auth.User, pipeline string, inputs map[string]any) (string, error) {
	c.lastPipe = pipeline
	c.lastIn = inputs
	return c.inner.SignPipelineContext(user, pipeline, inputs)
}

type captureMCPGate struct {
	lastPipe   string
	lastInputs map[string]any
	lastSecret string
}

func (g *captureMCPGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	switch req.PipelineName {
	case "auth.me":
		return &botgate.ExecuteResult{Output: map[string]any{}}, nil
	case "pipeline.list":
		return &botgate.ExecuteResult{Output: map[string]any{"pipelines": []any{
			map[string]any{"name": "order.get", "kind": "query"},
		}}}, nil
	default:
		g.lastPipe = req.PipelineName
		g.lastInputs = req.Inputs
		g.lastSecret = req.Secrets["token"]
		return &botgate.ExecuteResult{Output: map[string]any{"ok": true}}, nil
	}
}

func (g *captureMCPGate) Command(_ context.Context, _ botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	return &botgate.ExecuteResult{Output: map[string]any{}}, nil
}

func TestMCPToolsCallPreservesLargeIntegerPrecision(t *testing.T) {
	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("mcp-sign-key")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	g := &captureMCPGate{}
	ex := &captureExchanger{inner: svc}
	h := mcp.New(g, mcp.WithPublicURL("https://example.com"), mcp.WithTokenExchanger(ex))

	post := func(session, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+plain)
		req.Header.Set("Accept", "application/json")
		if session != "" {
			req.Header.Set("MCP-Session-Id", session)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	initRec := post("", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	sid := initRec.Header().Get("MCP-Session-Id")
	if initRec.Code != http.StatusOK || sid == "" {
		t.Fatalf("init = %d sid=%q body=%s", initRec.Code, sid, initRec.Body.String())
	}

	call := func(id string) string {
		t.Helper()
		rec := post(sid, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"query","arguments":{"pipeline":"order.get","inputs":{"id":`+id+`}}}}`)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"isError":true`) {
			t.Fatalf("tools/call(%s) = %d body=%s", id, rec.Code, rec.Body.String())
		}
		gotSign, ok := ex.lastIn["id"].(json.Number)
		if !ok || gotSign.String() != id {
			t.Fatalf("SignPipelineContext inputs[id] = %T(%v), want json.Number(%s)", ex.lastIn["id"], ex.lastIn["id"], id)
		}
		gotGate, ok := g.lastInputs["id"].(json.Number)
		if !ok || gotGate.String() != id {
			t.Fatalf("gate inputs[id] = %T(%v), want json.Number(%s)", g.lastInputs["id"], g.lastInputs["id"], id)
		}
		return g.lastSecret
	}

	tokA := call("9007199254740992")
	tokB := call("9007199254740993")
	if tokA == tokB {
		t.Fatal("expected distinct hbsc1 tokens for 9007199254740992 and 9007199254740993")
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.get", map[string]any{"id": int64(9007199254740992)}); err != nil {
		t.Fatalf("tokA failed self-verification: %v", err)
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.get", map[string]any{"id": int64(9007199254740993)}); err == nil {
		t.Fatal("expected tokA to fail verification against 9007199254740993")
	}
	if _, err := svc.VerifyPipelineContext(tokB, "order.get", map[string]any{"id": int64(9007199254740992)}); err == nil {
		t.Fatal("expected tokB to fail verification against 9007199254740992")
	}
}
