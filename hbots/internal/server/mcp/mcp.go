package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

// Gate 是 MCP 处理器依赖的入站编排内核接口。
type Gate interface {
	Command(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
	Query(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
}

// TokenExchanger 负责校验外部凭据并签发绑定请求的 hbsc1: 内部票据。
type TokenExchanger interface {
	AuthenticateExternalToken(plain, oauthPublicURL string) (*auth.User, error)
	SignPipelineContext(user auth.User, pipeline string, inputs map[string]any) (string, error)
}

// MCP 协议版本、会话有效期与最大会话数量常量。
const (
	protocolVersion = "2025-11-25"
	sessionTTL      = 30 * time.Minute
	maxSessions     = 256
)

// Handler 通过 Streamable HTTP 提供 JSON-RPC MCP 方法服务。
type Handler struct {
	gate      Gate
	exchanger TokenExchanger
	publicURL string
	mu        sync.Mutex
	sessions  map[string]time.Time
}

// Option 配置 MCP [Handler]。
type Option func(*Handler)

// WithPublicURL 设置用于 OAuth WWW-Authenticate 元数据链接的公网来源地址。
func WithPublicURL(publicURL string) Option {
	return func(h *Handler) {
		h.publicURL = publicURL
	}
}

// WithTokenExchanger 配置将外部令牌交换为 hbsc1: 内部上下文的交换器。
func WithTokenExchanger(ex TokenExchanger) Option { return func(h *Handler) { h.exchanger = ex } }

// New 返回将工具调用转发至 g 的 MCP 处理器。
func New(g Gate, opts ...Option) *Handler {
	h := &Handler{gate: g, sessions: map[string]time.Time{}}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// ServeHTTP 执行 Bearer/OAuth 鉴权并按 HTTP 方法分发 MCP 请求。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := parseBearerToken(r.Header.Get("Authorization"))
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		w.Header().Set("WWW-Authenticate", oauth.WWWAuthenticate(oauth.RequestOrigin(r, h.publicURL), ""))
		httpError(w, 401, "missing bearer token")
		return
	}
	var (
		user *auth.User
		err  error
	)
	switch {
	case auth.IsSignedContext(token):
		err = auth.ErrUnauthorized
	case h.exchanger == nil:
		err = errors.New("unauthorized")
	default:
		user, err = h.exchanger.AuthenticateExternalToken(token, h.publicURL)
	}
	if err != nil {
		if errors.Is(err, auth.ErrUnauthorized) {
			w.Header().Set("WWW-Authenticate", oauth.WWWAuthenticate(oauth.RequestOrigin(r, h.publicURL), "invalid_token"))
		}
		httpError(w, http.StatusUnauthorized, err.Error())
		return
	}
	switch r.Method {
	case http.MethodDelete:
		h.dropSession(w, r)
	case http.MethodGet:
		http.Error(w, "sse listen is not offered", http.StatusMethodNotAllowed)
	case http.MethodPost:
		h.post(w, r, user)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// signSecrets 为目标流水线签发绑定入参的内部 hbsc1: 凭据映射。
func (h *Handler) signSecrets(user *auth.User, pipeline string, inputs map[string]any) (map[string]string, error) {
	encoded, err := h.exchanger.SignPipelineContext(*user, pipeline, inputs)
	return map[string]string{"token": encoded}, err
}

// post 校验身份会话后解析 JSON-RPC 请求体并分发执行。
func (h *Handler) post(w http.ResponseWriter, r *http.Request, user *auth.User) {
	meSecrets, err := h.signSecrets(user, "auth.me", nil)
	if err != nil {
		httpError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if _, err := h.gate.Query(r.Context(), botgate.ExecuteRequest{PipelineName: "auth.me", Secrets: meSecrets}); err != nil {
		switch {
		case errors.Is(err, botgate.ErrInvalidState):
			httpError(w, http.StatusServiceUnavailable, "服务未就绪")
		case isInvalidCredentialError(err):
			w.Header().Set("WWW-Authenticate", oauth.WWWAuthenticate(oauth.RequestOrigin(r, h.publicURL), "invalid_token"))
			httpError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, botgate.ErrForbidden), errors.Is(err, botgate.ErrGuardDenied):
			httpError(w, http.StatusForbidden, err.Error())
		default:
			httpError(w, http.StatusUnauthorized, err.Error())
		}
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
	result, code, msg := h.dispatch(r, method, raw["params"], user)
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

// dispatch 分发 initialize、ping、tools/list 与 tools/call JSON-RPC 方法。
func (h *Handler) dispatch(r *http.Request, method string, params json.RawMessage, user *auth.User) (any, int, string) {
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "hbots", "version": "0.0.0-dev"}}, 0, ""
	case "ping":
		return map[string]any{}, 0, ""
	case "tools/list":
		kinds, err := h.pipelineKinds(r, user)
		if err != nil {
			return nil, -32000, err.Error()
		}
		return map[string]any{"tools": []map[string]any{toolSchema("query", kinds, contract.KindQuery), toolSchema("cmd", kinds, contract.KindCommand)}}, 0, ""
	case "tools/call":
		return h.call(r, params, user)
	default:
		return nil, -32601, "method not found"
	}
}

// call 处理 tools/call 调用，核验流水线类型后转发至内核执行。
func (h *Handler) call(r *http.Request, params json.RawMessage, user *auth.User) (any, int, string) {
	var in struct {
		Name      string `json:"name"`
		Arguments struct {
			Pipeline string         `json:"pipeline"`
			Inputs   map[string]any `json:"inputs"`
		} `json:"arguments"`
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.UseNumber()
	if dec.Decode(&in) != nil || strings.TrimSpace(in.Arguments.Pipeline) == "" {
		return nil, -32602, "tools/call requires name and arguments.pipeline"
	}
	kinds, err := h.pipelineKinds(r, user)
	if err != nil {
		if errors.Is(err, botgate.ErrInvalidState) {
			return toolErr("服务未就绪"), 0, ""
		}
		return toolErr(err.Error()), 0, ""
	}
	kind, ok := kinds[in.Arguments.Pipeline]
	if !ok {
		return toolErr("pipeline not found"), 0, ""
	}
	secrets, err := h.signSecrets(user, in.Arguments.Pipeline, in.Arguments.Inputs)
	if err != nil {
		if errors.Is(err, botgate.ErrInvalidState) {
			return toolErr("服务未就绪"), 0, ""
		}
		return toolErr(err.Error()), 0, ""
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
		if errors.Is(err, botgate.ErrInvalidState) {
			return toolErr("服务未就绪"), 0, ""
		}
		return toolErr(err.Error()), 0, ""
	}
	raw, _ := json.Marshal(res)
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}}, 0, ""
}

// pipelineKinds 通过 pipeline.list 查询当前可用流水线及其 kind 映射。
func (h *Handler) pipelineKinds(r *http.Request, user *auth.User) (map[string]string, error) {
	secrets, err := h.signSecrets(user, "pipeline.list", nil)
	if err != nil {
		return nil, err
	}
	listed, err := h.gate.Query(r.Context(), botgate.ExecuteRequest{PipelineName: "pipeline.list", Secrets: secrets})
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{}
	items, _ := listed.Output["pipelines"].([]any)
	for _, item := range items {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		kind, _ := m["kind"].(string)
		if name == "" {
			continue
		}
		kinds[name] = kind
	}
	return kinds, nil
}

// toolSchema 生成 query 或 cmd 工具的 JSON Schema 描述。
func toolSchema(name string, kinds map[string]string, kind contract.PipelineKind) map[string]any {
	names := []string{}
	for pipe, k := range kinds {
		if k == string(kind) {
			names = append(names, pipe)
		}
	}
	return map[string]any{"name": name, "description": "Available pipelines: " + strings.Join(names, ", "), "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"pipeline": map[string]any{"type": "string", "enum": names}, "inputs": map[string]any{"type": "object"}}, "required": []string{"pipeline"}}}
}

// knownSession 校验 MCP-Session-Id 是否存在且未过期并续期。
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

// pruneSessionsLocked 在持有锁时清理过期会话并在超上限时淘汰最旧会话。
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

// dropSession 处理 DELETE /mcp 请求以销毁指定 MCP 会话。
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

// toolErr 构造 MCP isError=true 的工具错误返回载荷。
func toolErr(msg string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": true}
}

// writeRPC 按请求 Accept 头以 JSON 或 SSE 格式写出 JSON-RPC 响应。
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

// isInvalidCredentialError 判定错误是否应映射为 401 invalid_token 质询。
func isInvalidCredentialError(err error) bool {
	if errors.Is(err, botgate.ErrUnauthorized) {
		return true
	}
	if !errors.Is(err, botgate.ErrGuardDenied) {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "lacks role") || strings.Contains(lower, "not in allowed list") {
		return false
	}
	for _, seg := range strings.Split(lower, ":") {
		switch strings.TrimSpace(seg) {
		case "unauthorized", "token is required":
			return true
		}
	}
	return false
}

// httpError 以 JSON 格式写出 HTTP 错误响应。
func httpError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// parseBearerToken 解析 Authorization 请求头中的 Bearer 令牌。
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
