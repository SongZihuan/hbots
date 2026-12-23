// Package mcp exposes BotGate cmd/query as a Streamable HTTP MCP endpoint.
package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
)

// Gate is the consumer-defined inbound interface required by the MCP handler.
type Gate interface {
	Command(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
	Query(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
}

const (
	protocolVersion = "2025-11-25"
	sessionTTL      = 30 * time.Minute
	maxSessions     = 256
)

var (
	allowedRE = regexp.MustCompile(`allowed\s*=\s*\[([^\]]*)\]`)
	roleRE    = regexp.MustCompile(`(?:^|[^\w])role\s*=\s*["']([^"']+)["']`)
	quotedRE  = regexp.MustCompile(`["']([^"']+)["']`)
	guardDef  = regexp.MustCompile(`(?m)^def\s+(guard[\w]*)\s*\(`)
	nextDefRE = regexp.MustCompile(`(?m)^def\s+`)
	branchRE  = regexp.MustCompile(`(?m)^\s*(if|elif)\b|^\s*else\s*:`)
)

// Handler serves JSON-RPC MCP methods over Streamable HTTP.
type Handler struct {
	gate         Gate
	pipelinesDir string
	mu           sync.Mutex
	sessions     map[string]time.Time
}

// New returns an MCP handler that forwards tools to g and discovers pipelines in dir.
func New(g Gate, pipelinesDir string) *Handler {
	return &Handler{gate: g, pipelinesDir: pipelinesDir, sessions: map[string]time.Time{}}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := parseBearerToken(r.Header.Get("Authorization"))
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		httpError(w, 401, "missing bearer token")
		return
	}
	secrets := map[string]string{"token": token}
	switch r.Method {
	case http.MethodDelete:
		h.dropSession(w, r)
	case http.MethodGet:
		http.Error(w, "sse listen is not offered", http.StatusMethodNotAllowed)
	case http.MethodPost:
		h.post(w, r, secrets)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) post(w http.ResponseWriter, r *http.Request, secrets map[string]string) {
	if _, err := h.gate.Query(r.Context(), botgate.ExecuteRequest{PipelineName: "auth.me", Secrets: secrets}); err != nil {
		status := 401
		if errors.Is(err, botgate.ErrForbidden) || errors.Is(err, botgate.ErrGuardDenied) {
			status = 403
		}
		httpError(w, status, err.Error())
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil {
		writeRPC(w, r, map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32700, "message": "parse error"}})
		return
	}
	method := strings.Trim(string(raw["method"]), `"`)
	if method == "" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if method != "initialize" && !h.knownSession(r.Header.Get("MCP-Session-Id")) {
		httpError(w, 400, "missing or unknown MCP-Session-Id")
		return
	}
	if _, hasID := raw["id"]; !hasID {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var id any
	_ = json.Unmarshal(raw["id"], &id)
	result, code, msg := h.dispatch(r, method, raw["params"], secrets)
	if method == "initialize" && code == 0 {
		var b [16]byte
		_, _ = rand.Read(b[:])
		sid := hex.EncodeToString(b[:])
		h.mu.Lock()
		h.pruneSessionsLocked(time.Now())
		h.sessions[sid] = time.Now()
		h.mu.Unlock()
		w.Header().Set("MCP-Session-Id", sid)
	}
	if code != 0 {
		writeRPC(w, r, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
		return
	}
	writeRPC(w, r, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (h *Handler) dispatch(r *http.Request, method string, params json.RawMessage, secrets map[string]string) (any, int, string) {
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "hbots", "version": "0.0.0-dev"}}, 0, ""
	case "ping":
		return map[string]any{}, 0, ""
	case "tools/list":
		visible, err := h.visible(r, secrets)
		if err != nil {
			return nil, -32000, err.Error()
		}
		return map[string]any{"tools": []map[string]any{toolSchema("query", visible, contract.KindQuery), toolSchema("cmd", visible, contract.KindCommand)}}, 0, ""
	case "tools/call":
		return h.call(r, params, secrets)
	default:
		return nil, -32601, "method not found"
	}
}

func (h *Handler) call(r *http.Request, params json.RawMessage, secrets map[string]string) (any, int, string) {
	var in struct {
		Name      string `json:"name"`
		Arguments struct {
			Pipeline string         `json:"pipeline"`
			Inputs   map[string]any `json:"inputs"`
		} `json:"arguments"`
	}
	if json.Unmarshal(params, &in) != nil || strings.TrimSpace(in.Arguments.Pipeline) == "" {
		return nil, -32602, "tools/call requires name and arguments.pipeline"
	}
	kinds, err := h.pipelineKinds(r, secrets)
	if err != nil {
		return toolErr(err.Error()), 0, ""
	}
	kind, ok := kinds[in.Arguments.Pipeline]
	if !ok {
		return toolErr("pipeline not found"), 0, ""
	}
	req := botgate.ExecuteRequest{PipelineName: in.Arguments.Pipeline, Inputs: in.Arguments.Inputs, Secrets: secrets}
	var res *botgate.ExecuteResult
	switch in.Name {
	case "query":
		if kind != string(contract.KindQuery) {
			return toolErr("pipeline is not a query"), 0, ""
		}
		res, err = h.gate.Query(r.Context(), req)
	case "cmd":
		if kind != string(contract.KindCommand) {
			return toolErr("pipeline is not a command"), 0, ""
		}
		res, err = h.gate.Command(r.Context(), req)
	default:
		return nil, -32602, "unknown tool"
	}
	if err != nil {
		return toolErr(err.Error()), 0, ""
	}
	raw, _ := json.Marshal(res)
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}}, 0, ""
}

func (h *Handler) visible(r *http.Request, secrets map[string]string) (map[string]string, error) {
	me, err := h.gate.Query(r.Context(), botgate.ExecuteRequest{PipelineName: "auth.me", Secrets: secrets})
	if err != nil {
		return nil, err
	}
	ident, _ := me.Output["identity"].(map[string]any)
	if ident == nil {
		ident = me.Output
	}
	id, _ := ident["id"].(string)
	roles := stringList(ident["roles"])
	kinds, files, err := h.listPipelines(r, secrets)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for name, kind := range kinds {
		if h.pipelineVisible(name, files[name], id, roles) {
			out[name] = kind
		}
	}
	return out, nil
}

func (h *Handler) pipelineKinds(r *http.Request, secrets map[string]string) (map[string]string, error) {
	kinds, _, err := h.listPipelines(r, secrets)
	return kinds, err
}

func (h *Handler) listPipelines(r *http.Request, secrets map[string]string) (map[string]string, map[string]string, error) {
	listed, err := h.gate.Query(r.Context(), botgate.ExecuteRequest{PipelineName: "pipeline.list", Secrets: secrets})
	if err != nil {
		return nil, nil, err
	}
	kinds, files := map[string]string{}, map[string]string{}
	items, _ := listed.Output["pipelines"].([]any)
	for _, item := range items {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		kind, _ := m["kind"].(string)
		file, _ := m["file_name"].(string)
		if name == "" {
			continue
		}
		kinds[name], files[name] = kind, file
	}
	return kinds, files, nil
}

func (h *Handler) pipelineVisible(name, file, id string, roles []string) bool {
	if file == "" {
		file = name + ".star"
	}
	raw, err := os.ReadFile(filepath.Join(h.pipelinesDir, filepath.Base(file)))
	if err != nil {
		return false
	}
	src := stripComments(guardSource(string(raw)))
	if src == "" {
		return false
	}
	code := stripStrings(src)
	branched := branchRE.MatchString(code) || strings.Contains(code, " if ") || strings.Contains(code, " else ")
	constrained, anyMatch, allMatch := false, false, true
	check := func(ok bool) {
		constrained = true
		if ok {
			anyMatch = true
		} else {
			allMatch = false
		}
	}
	for _, m := range roleRE.FindAllStringSubmatch(src, -1) {
		if len(m) == 2 {
			check(contains(roles, m[1]))
		}
	}
	for _, m := range allowedRE.FindAllStringSubmatch(src, -1) {
		names := quotedRE.FindAllStringSubmatch(m[1], -1)
		if len(names) == 0 {
			continue
		}
		ok := false
		for _, item := range names {
			if item[1] == "*" || item[1] == id {
				ok = true
			}
			if role, okRole := strings.CutPrefix(item[1], "role:"); okRole && contains(roles, role) {
				ok = true
			}
		}
		check(ok)
	}
	if !constrained {
		return true
	}
	if branched {
		return anyMatch
	}
	return allMatch
}

func stripStrings(src string) string {
	var b strings.Builder
	quote := byte(0)
	for i := 0; i < len(src); i++ {
		c := src[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			if c == '\n' {
				b.WriteByte('\n')
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func stripComments(src string) string {
	var b strings.Builder
	for _, line := range strings.Split(src, "\n") {
		quote, cut := byte(0), -1
		for i := 0; i < len(line); i++ {
			c := line[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				continue
			}
			if c == '#' {
				cut = i
				break
			}
		}
		if cut >= 0 {
			line = line[:cut]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func guardSource(src string) string {
	idxs := guardDef.FindAllStringIndex(src, -1)
	if len(idxs) == 0 {
		return ""
	}
	var b strings.Builder
	for _, idx := range idxs {
		rest := src[idx[0]:]
		if next := nextDefRE.FindStringIndex(rest[1:]); next != nil {
			rest = rest[:next[0]+1]
		}
		b.WriteString(rest)
		b.WriteByte('\n')
	}
	return b.String()
}

func toolSchema(name string, visible map[string]string, kind contract.PipelineKind) map[string]any {
	names := []string{}
	for pipe, k := range visible {
		if k == string(kind) {
			names = append(names, pipe)
		}
	}
	return map[string]any{"name": name, "description": "Visible pipelines: " + strings.Join(names, ", "), "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"pipeline": map[string]any{"type": "string", "enum": names}, "inputs": map[string]any{"type": "object"}}, "required": []string{"pipeline"}}}
}

func (h *Handler) knownSession(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen, ok := h.sessions[id]
	if id == "" || !ok || time.Since(seen) > sessionTTL {
		delete(h.sessions, id)
		return false
	}
	h.sessions[id] = time.Now()
	return true
}

func (h *Handler) pruneSessionsLocked(now time.Time) {
	for id, seen := range h.sessions {
		if now.Sub(seen) > sessionTTL {
			delete(h.sessions, id)
		}
	}
	for len(h.sessions) >= maxSessions {
		var oldest string
		var oldestAt time.Time
		for id, seen := range h.sessions {
			if oldest == "" || seen.Before(oldestAt) {
				oldest, oldestAt = id, seen
			}
		}
		delete(h.sessions, oldest)
	}
}

func (h *Handler) dropSession(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("MCP-Session-Id")
	h.mu.Lock()
	_, ok := h.sessions[id]
	delete(h.sessions, id)
	h.mu.Unlock()
	if !ok {
		httpError(w, 404, "unknown MCP-Session-Id")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func stringList(v any) []string {
	var out []string
	switch items := v.(type) {
	case []any:
		for _, item := range items {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = items
	}
	return out
}

func toolErr(msg string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": true}
}

func writeRPC(w http.ResponseWriter, r *http.Request, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") && !strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message\ndata: " + string(raw) + "\n\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(raw, '\n'))
}

func httpError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func parseBearerToken(hdr string) string {
	trimmed := strings.TrimSpace(hdr)
	if trimmed == "" {
		return ""
	}
	const prefix = "Bearer"
	if len(trimmed) >= len(prefix) && strings.EqualFold(trimmed[:len(prefix)], prefix) {
		rest := trimmed[len(prefix):]
		if rest == "" {
			return ""
		}
		if rest[0] == ' ' || rest[0] == '\t' {
			return strings.TrimSpace(rest)
		}
	}
	return trimmed
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
