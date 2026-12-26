package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
)

type fakeExchanger struct {
	signed string
	err    error
}

func (e fakeExchanger) ExchangeSignedContext(string) (string, error) {
	if e.err != nil {
		return "", e.err
	}
	if e.signed != "" {
		return e.signed, nil
	}
	return `{"user_id":"u1","username":"alice","roles":["admin"],"status":"active","expires_at":"2027-01-01T00:00:00Z","signature":"sig"}`, nil
}

type fakeGate struct {
	authErr     error
	lastSecrets map[string]string
}

func (f *fakeGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	f.lastSecrets = req.Secrets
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
	f.lastSecrets = req.Secrets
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
	h := New(&fakeGate{}, WithTokenExchanger(fakeExchanger{}))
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
	h := New(&fakeGate{}, WithTokenExchanger(fakeExchanger{}))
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
	h := New(&fakeGate{}, WithPublicURL("https://example.com"), WithTokenExchanger(fakeExchanger{}))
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

	hDerived := New(&fakeGate{}, WithTokenExchanger(fakeExchanger{}))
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
			name:     "ErrGuardDenied invalid signed context",
			err:      fmt.Errorf("%w: stage %q: invalid signed context", botgate.ErrGuardDenied, "guard"),
			wantCode: http.StatusUnauthorized,
			wantWWW:  wantInvalid,
		},
		{
			name:     "ErrGuardDenied signed context expired",
			err:      fmt.Errorf("%w: stage %q: signed context expired", botgate.ErrGuardDenied, "guard"),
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
			h := New(&fakeGate{authErr: tc.err}, WithPublicURL("https://example.com"), WithTokenExchanger(fakeExchanger{}))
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
	const signed = auth.SignedContextPrefix + "sc-ticket"
	fg := &fakeGate{}
	h := New(fg, WithPublicURL("https://example.com"), WithTokenExchanger(fakeExchanger{signed: signed}))

	// Valid Authorization: Bearer token
	rBearer := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	rBearer.Header.Set("Authorization", "Bearer static-tok")
	wBearer := httptest.NewRecorder()
	h.ServeHTTP(wBearer, rBearer)
	if wBearer.Code != http.StatusOK || wBearer.Header().Get("MCP-Session-Id") == "" {
		t.Fatalf("bearer init = %d session=%q body=%s", wBearer.Code, wBearer.Header().Get("MCP-Session-Id"), wBearer.Body.String())
	}
	if fg.lastSecrets[auth.SignedContextSecretKey] != signed || fg.lastSecrets["token"] != signed || strings.Contains(fg.lastSecrets["token"], "static-tok") {
		t.Fatalf("expected signed context in both signed_context and token without raw bearer, got %#v", fg.lastSecrets)
	}

	// Valid ?token= query parameter
	rQuery := httptest.NewRequest(http.MethodPost, "/mcp?token=query-tok", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	wQuery := httptest.NewRecorder()
	h.ServeHTTP(wQuery, rQuery)
	sid := wQuery.Header().Get("MCP-Session-Id")
	if wQuery.Code != http.StatusOK || sid == "" {
		t.Fatalf("query token init = %d session=%q body=%s", wQuery.Code, sid, wQuery.Body.String())
	}
	if fg.lastSecrets[auth.SignedContextSecretKey] != signed || fg.lastSecrets["token"] != signed || strings.Contains(fg.lastSecrets["token"], "query-tok") {
		t.Fatalf("expected signed context in both signed_context and token for query token, got %#v", fg.lastSecrets)
	}

	rPing := httptest.NewRequest(http.MethodPost, "/mcp?token=query-tok", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	rPing.Header.Set("MCP-Session-Id", sid)
	wPing := httptest.NewRecorder()
	h.ServeHTTP(wPing, rPing)
	if wPing.Code != http.StatusOK || !strings.Contains(wPing.Body.String(), `"result":{}`) {
		t.Fatalf("query token ping = %d body=%s", wPing.Code, wPing.Body.String())
	}

	// Missing exchanger or signing key fails closed with 503.
	for _, tc := range []struct {
		name string
		h    *Handler
	}{
		{"nil exchanger", New(&fakeGate{}, WithPublicURL("https://example.com"))},
		{"missing sign key", New(&fakeGate{}, WithPublicURL("https://example.com"), WithTokenExchanger(fakeExchanger{err: auth.ErrSigningKeyRequired}))},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		req.Header.Set("Authorization", "Bearer static-tok")
		rec := httptest.NewRecorder()
		tc.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status = %d, want 503 body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// Exchanger rejection returns 401 with error="invalid_token".
	hInvalid := New(&fakeGate{}, WithPublicURL("https://example.com"), WithTokenExchanger(fakeExchanger{err: errors.New("unauthorized")}))
	badReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	badReq.Header.Set("Authorization", "Bearer bad-tok")
	badRec := httptest.NewRecorder()
	hInvalid.ServeHTTP(badRec, badReq)
	const wantInvalid = `Bearer realm="mcp", resource_metadata="https://example.com/.well-known/oauth-protected-resource/mcp", scope="mcp", error="invalid_token"`
	if badRec.Code != http.StatusUnauthorized || badRec.Header().Get("WWW-Authenticate") != wantInvalid {
		t.Fatalf("invalid exchange = %d WWW=%q, want 401 %q", badRec.Code, badRec.Header().Get("WWW-Authenticate"), wantInvalid)
	}
}
