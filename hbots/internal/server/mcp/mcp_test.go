package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate"
)

type fakeGate struct {
	authErr error
}

func (f fakeGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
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

func (fakeGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	if req.PipelineName == "admin.only" {
		return nil, errors.New("guard denied: role admin required")
	}
	return &botgate.ExecuteResult{Output: map[string]any{}}, nil
}

func rpc(t *testing.T, h *Handler, session, body string) map[string]any {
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
	h := New(fakeGate{})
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
}

func TestToolsCallDeferredToGuard(t *testing.T) {
	h := New(fakeGate{})
	sid := rpc(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)["session"].(string)
	out := rpc(t, h, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cmd","arguments":{"pipeline":"admin.only"}}}`)
	res := out["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("expected isError, got %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "guard denied") {
		t.Fatalf("expected guard denial, got %q", text)
	}
}

func TestParseBearerTokenCaseInsensitive(t *testing.T) {
	tests := []struct {
		hdr  string
		want string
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
		if got := parseBearerToken(tc.hdr); got != tc.want {
			t.Fatalf("parseBearerToken(%q) = %q, want %q", tc.hdr, got, tc.want)
		}
	}
}

func TestMissingTokenReturnsWWWAuthenticate(t *testing.T) {
	const wantPublic = `Bearer realm="mcp", resource_metadata="https://example.com/.well-known/oauth-protected-resource/mcp", scope="mcp"`
	h := New(fakeGate{}, WithPublicURL("https://example.com"))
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

	hDerived := New(fakeGate{})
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
	hUnauth := New(fakeGate{authErr: botgate.ErrUnauthorized}, WithPublicURL("https://example.com"))
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	r.Header.Set("Authorization", "Bearer bad-tok")
	w := httptest.NewRecorder()
	hUnauth.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if got := w.Header().Get("WWW-Authenticate"); got != wantInvalid {
		t.Fatalf("WWW-Authenticate = %q, want %q", got, wantInvalid)
	}

	for _, errVal := range []error{botgate.ErrForbidden, botgate.ErrGuardDenied} {
		hDeny := New(fakeGate{authErr: errVal}, WithPublicURL("https://example.com"))
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		hDeny.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%v status = %d, want 403", errVal, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "" {
			t.Fatalf("%v WWW-Authenticate = %q, want empty", errVal, got)
		}
	}
}

func TestStaticBearerAndQueryTokenCompatibility(t *testing.T) {
	h := New(fakeGate{}, WithPublicURL("https://example.com"))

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
}
