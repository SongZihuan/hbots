package opsapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
)

const (
	// ServiceNotReadyMessage 是内核未就绪时 Ops 接口统一返回的错误文案。
	ServiceNotReadyMessage = "服务未就绪"
	// opsMaxBodyBytes 限制 Ops 管理接口 JSON 请求体大小上限。
	opsMaxBodyBytes = 256 << 10
)

// PipelineStore 定义 /v1/ops/pipelines* 所需的流水线查询与热重载接口。
type PipelineStore interface {
	ListPipelines(ctx context.Context) ([]*botgate.Pipeline, error)
	GetPipeline(ctx context.Context, name string) (*botgate.Pipeline, error)
	ReloadPipelines() error
}

// Options 配置 [NewHandler] 构建的 Ops HTTP 处理器。
type Options struct {
	// Auth 提供管理员令牌校验以及用户/令牌/OAuth 管理能力。
	Auth *auth.Service
	// Secrets 提供 X25519 公钥查询与密文密钥管理；为 nil 时对应接口返回 503。
	Secrets *secret.Service
	// Notify 提供出站 Webhook 管理与测试投递；为 nil 时对应接口返回 503。
	Notify *notify.Service
	// Pipelines 提供已加载流水线查询与热重载；为 nil 时对应接口返回 503。
	Pipelines PipelineStore
	// PipelinesDir 是服务端流水线目录路径。
	PipelinesDir string
	// Pair 管理仅存内存的一次性配对码兑换；为 nil 时 /v1/ops/pair 返回 503。
	Pair *PairManager
	// Version 是 /v1/ops/status 返回的服务端构建版本号。
	Version string
	// Addr 是主监听地址。
	Addr string
	// OpsAddr 是独立 Ops 监听地址；未拆分时为空。
	OpsAddr string
	// StartedAt 是服务端启动 UTC 时间；零值时取当前 UTC 时间。
	StartedAt time.Time
	// Ready 返回内核当前是否就绪；为 nil 时视为始终就绪。
	Ready func() bool
}

// opsHandler 保存 Ops HTTP 处理器依赖的各子系统服务与运行态配置。
type opsHandler struct {
	auth                   *auth.Service
	secrets                *secret.Service
	notify                 *notify.Service
	pipelines              PipelineStore
	pipelinesDir           string
	pipelineMu             sync.Mutex
	pair                   *PairManager
	version, addr, opsAddr string
	startedAt              time.Time
	ready                  func() bool
}

// NewHandler 装配 /v1/ops/pair 及受管理员令牌保护的 /v1/ops/* 路由处理器。
func NewHandler(opts Options) http.Handler {
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "0.0.0-dev"
	}
	startedAt := opts.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	h := &opsHandler{
		auth:         opts.Auth,
		secrets:      opts.Secrets,
		notify:       opts.Notify,
		pipelines:    opts.Pipelines,
		pipelinesDir: opts.PipelinesDir,
		pair:         opts.Pair,
		version:      version,
		addr:         opts.Addr,
		opsAddr:      opts.OpsAddr,
		startedAt:    startedAt,
		ready:        opts.Ready,
	}

	authed := http.NewServeMux()
	authed.HandleFunc("GET /v1/ops/status", func(w http.ResponseWriter, _ *http.Request) {
		resp := commonopsapi.StatusResponse{
			Status:    "running",
			Version:   h.version,
			StartedAt: h.startedAt,
			Addr:      h.addr,
			OpsAddr:   h.opsAddr,
		}
		if h.secrets != nil {
			resp.SealPublicKey = base64.StdEncoding.EncodeToString(h.secrets.PublicKey())
		}
		writeJSON(w, http.StatusOK, resp)
	})
	authed.HandleFunc("GET /v1/ops/users", h.handleListUsers)
	authed.HandleFunc("POST /v1/ops/users", h.handleCreateUser)
	authed.HandleFunc("PUT /v1/ops/users/{id}/roles", h.handleSetRoles)
	authed.HandleFunc("POST /v1/ops/users/{id}/freeze", func(w http.ResponseWriter, r *http.Request) {
		u, err := h.auth.FreezeUser(r.PathValue("id"))
		writeOpsAuth(w, http.StatusOK, toDTOUserPtr(u), err)
	})
	authed.HandleFunc("POST /v1/ops/users/{id}/unfreeze", func(w http.ResponseWriter, r *http.Request) {
		u, err := h.auth.UnfreezeUser(r.PathValue("id"))
		writeOpsAuth(w, http.StatusOK, toDTOUserPtr(u), err)
	})
	authed.HandleFunc("POST /v1/ops/users/{id}/tokens", func(w http.ResponseWriter, r *http.Request) {
		plain, info, err := h.auth.IssueToken(r.PathValue("id"))
		if err != nil {
			writeOpsAuth(w, http.StatusCreated, nil, err)
			return
		}
		writeJSON(w, http.StatusCreated, commonopsapi.IssuedTokenResponse{
			TokenInfo: commonopsapi.TokenInfo{
				ID:        info.ID,
				UserID:    info.UserID,
				CreatedAt: info.CreatedAt,
				Revoked:   info.Revoked,
			},
			Token: plain,
		})
	})
	authed.HandleFunc("GET /v1/ops/users/{id}/tokens", h.handleListTokens)
	authed.HandleFunc("DELETE /v1/ops/users/{id}/tokens/{token_id}", h.handleRevokeToken)
	authed.HandleFunc("POST /v1/ops/oauth/grants", h.handleIssueOAuthGrant)
	authed.HandleFunc("GET /v1/ops/users/{id}/oauth/sessions", h.handleListOAuthSessions)
	authed.HandleFunc("DELETE /v1/ops/users/{id}/oauth/sessions/{family_id}", func(w http.ResponseWriter, r *http.Request) {
		uid, fid := r.PathValue("id"), r.PathValue("family_id")
		writeOpsAuth(w, http.StatusOK, commonopsapi.RevokeOAuthSessionResponse{
			UserID:   uid,
			FamilyID: fid,
			Revoked:  true,
		}, h.auth.RevokeOAuthSession(uid, fid))
	})
	authed.HandleFunc("GET /v1/ops/secrets/public-key", h.withSecrets(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, commonopsapi.SecretPublicKeyResponse{
			Algorithm: commonopsapi.SealAlgorithm,
			PublicKey: base64.StdEncoding.EncodeToString(h.secrets.PublicKey()),
		})
	}))
	authed.HandleFunc("GET /v1/ops/secrets", h.withSecrets(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, commonopsapi.SecretListResponse{Secrets: h.secrets.ListNames()})
	}))
	authed.HandleFunc("PUT /v1/ops/secrets/{name}", h.withSecrets(h.handleSetSecret))
	authed.HandleFunc("DELETE /v1/ops/secrets/{name}", h.withSecrets(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.PathValue("name"))
		if name == "" {
			writeOpsErr(w, http.StatusBadRequest, "secret name is required")
		} else if err := h.secrets.Delete(name); err != nil {
			writeOpsErr(w, http.StatusInternalServerError, "failed to delete secret")
		} else {
			writeJSON(w, http.StatusOK, commonopsapi.DeleteSecretResponse{Name: name, Deleted: true})
		}
	}))
	authed.HandleFunc("GET /v1/ops/pipelines", h.withPipelines(h.handleListPipelines))
	authed.HandleFunc("POST /v1/ops/pipelines/check", h.withPipelines(h.handleCheckPipeline))
	authed.HandleFunc("GET /v1/ops/pipelines/{name}", h.withPipelines(h.handleGetPipeline))
	authed.HandleFunc("PUT /v1/ops/pipelines/{name}", h.withPipelines(h.handlePushPipeline))
	authed.HandleFunc("DELETE /v1/ops/pipelines/{name}", h.withPipelines(h.handleDeletePipeline))
	authed.HandleFunc("GET /v1/ops/webhooks", h.withNotify(h.handleListWebhooks))
	authed.HandleFunc("POST /v1/ops/webhooks", h.withNotify(h.handleUpsertWebhook))
	authed.HandleFunc("PUT /v1/ops/webhooks/{id}", h.withNotify(h.handleUpsertWebhook))
	authed.HandleFunc("DELETE /v1/ops/webhooks/{id}", h.withNotify(func(w http.ResponseWriter, r *http.Request) {
		h.handleWebhookByID(w, r, "delete", h.notify.DeleteWebhook, false)
	}))
	authed.HandleFunc("POST /v1/ops/webhooks/{id}/test", h.withNotify(func(w http.ResponseWriter, r *http.Request) {
		h.handleWebhookByID(w, r, "test", h.notify.TestWebhook, true)
	}))

	root := http.NewServeMux()
	root.HandleFunc("POST /v1/ops/pair", func(w http.ResponseWriter, r *http.Request) {
		if h.pair == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
			return
		}
		h.pair.HandleOpsRedeem(w, r)
	})
	root.Handle("/v1/ops/", h.requireAdmin(authed))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if h.ready != nil && !h.ready() {
			writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
			return
		}
		root.ServeHTTP(w, r)
	})
}

// requireAdmin 中间件校验 Bearer 令牌并要求具备 admin 角色。
func (h *opsHandler) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.auth == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
			return
		}
		token := parseBearerToken(r.Header.Get("Authorization"))
		if token == "" {
			writeOpsErr(w, http.StatusUnauthorized, "unauthorized")
		} else if user, err := h.auth.VerifyToken(token); err != nil {
			writeOpsErr(w, http.StatusUnauthorized, "unauthorized")
		} else if !slices.Contains(user.Roles, "admin") {
			writeOpsErr(w, http.StatusForbidden, "forbidden: admin role required")
		} else {
			next.ServeHTTP(w, r)
		}
	})
}

// withSecrets 中间件确保密钥子系统已装配。
func (h *opsHandler) withSecrets(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.secrets == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, "secret service unavailable")
			return
		}
		next(w, r)
	}
}

// handleListUsers 处理 GET /v1/ops/users 用户列表查询。
func (h *opsHandler) handleListUsers(w http.ResponseWriter, _ *http.Request) {
	raw, err := h.auth.ListUsers()
	if err != nil {
		writeOpsAuth(w, http.StatusOK, nil, err)
		return
	}
	users := make([]commonopsapi.User, len(raw))
	for i, u := range raw {
		users[i] = toDTOUser(u)
	}
	writeJSON(w, http.StatusOK, commonopsapi.UserListResponse{Users: users})
}

// handleCreateUser 处理 POST /v1/ops/users 创建用户请求。
func (h *opsHandler) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req commonopsapi.CreateUserRequest
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Name) == "" || !validRolesInput(req.Roles) {
		writeOpsErr(w, http.StatusBadRequest, "name and non-empty roles are required")
		return
	}
	u, err := h.auth.CreateUser(req.Name, req.Roles)
	writeOpsAuth(w, http.StatusCreated, toDTOUserPtr(u), err)
}

// handleSetRoles 处理 PUT /v1/ops/users/{id}/roles 更新用户角色请求。
func (h *opsHandler) handleSetRoles(w http.ResponseWriter, r *http.Request) {
	var req commonopsapi.SetUserRolesRequest
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	if !validRolesInput(req.Roles) {
		writeOpsErr(w, http.StatusBadRequest, "non-empty roles are required")
		return
	}
	u, err := h.auth.SetRoles(r.PathValue("id"), req.Roles)
	writeOpsAuth(w, http.StatusOK, toDTOUserPtr(u), err)
}

// handleListTokens 处理 GET /v1/ops/users/{id}/tokens 令牌元数据查询。
func (h *opsHandler) handleListTokens(w http.ResponseWriter, r *http.Request) {
	raw, err := h.auth.ListTokens(r.PathValue("id"))
	if err != nil {
		writeOpsAuth(w, http.StatusOK, nil, err)
		return
	}
	tokens := make([]commonopsapi.TokenInfo, len(raw))
	for i, tok := range raw {
		tokens[i] = commonopsapi.TokenInfo{
			ID:        tok.ID,
			UserID:    tok.UserID,
			CreatedAt: tok.CreatedAt,
			Revoked:   tok.Revoked,
		}
	}
	writeJSON(w, http.StatusOK, commonopsapi.TokenListResponse{Tokens: tokens})
}

// handleRevokeToken 处理 DELETE /v1/ops/users/{id}/tokens/{token_id} 吊销令牌请求。
func (h *opsHandler) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	userID, tokenID := r.PathValue("id"), r.PathValue("token_id")
	tokens, err := h.auth.ListTokens(userID)
	if err != nil {
		writeOpsAuth(w, http.StatusOK, nil, err)
		return
	}
	for _, tok := range tokens {
		if tok.ID == tokenID {
			writeOpsAuth(w, http.StatusOK, commonopsapi.RevokeTokenResponse{
				ID:      tokenID,
				UserID:  userID,
				Revoked: true,
			}, h.auth.RevokeToken(tokenID))
			return
		}
	}
	writeOpsErr(w, http.StatusNotFound, "token not found")
}

// handleIssueOAuthGrant 处理 POST /v1/ops/oauth/grants 签发一次性 OAuth 授权码。
func (h *opsHandler) handleIssueOAuthGrant(w http.ResponseWriter, r *http.Request) {
	var req commonopsapi.IssueOAuthGrantRequest
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	grant, err := h.auth.IssueOAuthGrant(req.User)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrOAuthUserRequired):
			writeOpsErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, auth.ErrOAuthUserNotFound):
			writeOpsErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, auth.ErrOAuthUserAmbiguous), errors.Is(err, auth.ErrOAuthUserUnavailable):
			writeOpsErr(w, http.StatusConflict, err.Error())
		default:
			writeOpsErr(w, http.StatusInternalServerError, "internal auth error")
		}
		return
	}
	writeJSON(w, http.StatusCreated, commonopsapi.OAuthGrant{
		Code:      grant.Code,
		UserID:    grant.UserID,
		Username:  grant.Username,
		ExpiresAt: grant.ExpiresAt,
	})
}

// handleListOAuthSessions 处理 GET /v1/ops/users/{id}/oauth/sessions 会话列表查询。
func (h *opsHandler) handleListOAuthSessions(w http.ResponseWriter, r *http.Request) {
	raw, err := h.auth.ListOAuthSessions(r.PathValue("id"))
	if err != nil {
		writeOpsAuth(w, http.StatusOK, nil, err)
		return
	}
	sessions := make([]commonopsapi.OAuthSession, len(raw))
	for i, s := range raw {
		sessions[i] = commonopsapi.OAuthSession{
			FamilyID:  s.FamilyID,
			ClientID:  s.ClientID,
			UserID:    s.UserID,
			Resource:  s.Resource,
			Scope:     s.Scope,
			CreatedAt: s.CreatedAt,
			ExpiresAt: s.ExpiresAt,
		}
	}
	writeJSON(w, http.StatusOK, commonopsapi.OAuthSessionListResponse{Sessions: sessions})
}

// handleSetSecret 处理 PUT /v1/ops/secrets/{name} 密文密钥写入请求。
func (h *opsHandler) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	var req commonopsapi.SetSecretRequest
	if name == "" {
		writeOpsErr(w, http.StatusBadRequest, "secret name is required")
		return
	}
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	encoded := strings.TrimSpace(req.Sealed)
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if encoded == "" || err != nil {
		writeOpsErr(w, http.StatusBadRequest, "valid base64 sealed payload is required")
		return
	}
	if err := h.secrets.SetSealed(name, raw); err != nil {
		msg := err.Error()
		if slices.ContainsFunc([]string{"truncated", "authentication failed", "invalid public key", "ecdh", "invalid nonce", "secret name is required"}, func(s string) bool { return strings.Contains(msg, s) }) {
			writeOpsErr(w, http.StatusBadRequest, "invalid or undecryptable sealed secret")
			return
		}
		writeOpsErr(w, http.StatusInternalServerError, "failed to store secret")
		return
	}
	writeJSON(w, http.StatusOK, commonopsapi.SetSecretResponse{Name: name})
}

// toDTOUser 将 auth.User 转换为 Ops API 传输对象。
func toDTOUser(u auth.User) commonopsapi.User {
	return commonopsapi.User{
		ID:     u.ID,
		Name:   u.Name,
		Status: u.Status,
		Roles:  append([]string(nil), u.Roles...),
	}
}

// toDTOUserPtr 安全转换可选的 *auth.User 指针为传输对象。
func toDTOUserPtr(u *auth.User) any {
	if u == nil {
		return nil
	}
	return toDTOUser(*u)
}

// parseBearerToken 从 Authorization 请求头中提取 Bearer 令牌。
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

// decodeOpsJSON 按大小上限解码请求体 JSON；失败时自动写出 400 响应。
func decodeOpsJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, opsMaxBodyBytes)).Decode(dst); err != nil {
		writeOpsErr(w, http.StatusBadRequest, "invalid json body")
		return false
	}
	return true
}

// validRolesInput 校验角色列表非空且不包含空白条目。
func validRolesInput(roles []string) bool {
	return len(roles) > 0 && !slices.ContainsFunc(roles, func(r string) bool { return strings.TrimSpace(r) == "" })
}

// writeJSON 以指定状态码写出 JSON 响应体。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeOpsErr 写出统一格式的 Ops JSON 错误响应。
func writeOpsErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, commonopsapi.ErrorResponse{Error: msg})
}

// writeOpsAuth 将认证服务错误映射为对应的 HTTP 状态码并写出响应。
func writeOpsAuth(w http.ResponseWriter, status int, payload any, err error) {
	if err == nil {
		writeJSON(w, status, payload)
		return
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not found"):
		writeOpsErr(w, http.StatusNotFound, msg)
	case strings.Contains(msg, "last active admin"), strings.Contains(msg, "user unavailable"):
		writeOpsErr(w, http.StatusConflict, msg)
	case strings.Contains(msg, "required"), strings.Contains(msg, "must not be empty"):
		writeOpsErr(w, http.StatusBadRequest, msg)
	default:
		writeOpsErr(w, http.StatusInternalServerError, "internal auth error")
	}
}
