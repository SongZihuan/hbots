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

type fakeGate struct{}

func (fakeGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	switch req.PipelineName {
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
