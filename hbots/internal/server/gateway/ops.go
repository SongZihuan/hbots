package gateway

import (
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
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
)

// Version is the build version reported by GET /v1/ops/status.
var Version = "0.0.0-dev"

const (
	opsMaxBodyBytes = 256 << 10
	sealAlgorithm   = "x25519-hkdf-sha256-aes-256-gcm"
)

// OpsStatusResponse is returned by GET /v1/ops/status.
type OpsStatusResponse struct {
	Status        string    `json:"status"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	Addr          string    `json:"addr"`
	OpsAddr       string    `json:"ops_addr,omitempty"`
	SealPublicKey string    `json:"seal_public_key,omitempty"`
}

type opsHandler struct {
	auth                   *auth.Service
	secrets                *secret.Service
	notify                 *notify.Service
	pipelines              opsPipelineStore
	pipelinesDir           string
	pipelineMu             sync.Mutex
	version, addr, opsAddr string
	startedAt              time.Time
}

func newOpsHandler(authSvc *auth.Service, secretSvc *secret.Service, pipelines opsPipelineStore, pipelinesDir, version, addr, opsAddr string, startedAt time.Time, notifySvc ...*notify.Service) http.Handler {
	if strings.TrimSpace(version) == "" {
		version = "0.0.0-dev"
	}
	h := &opsHandler{auth: authSvc, secrets: secretSvc, pipelines: pipelines, pipelinesDir: pipelinesDir, version: version, addr: addr, opsAddr: opsAddr, startedAt: startedAt}
	if len(notifySvc) > 0 {
		h.notify = notifySvc[0]
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ops/status", func(w http.ResponseWriter, _ *http.Request) {
		resp := OpsStatusResponse{Status: "running", Version: h.version, StartedAt: h.startedAt, Addr: h.addr, OpsAddr: h.opsAddr}
		if h.secrets != nil {
			resp.SealPublicKey = base64.StdEncoding.EncodeToString(h.secrets.PublicKey())
		}
		writeJSON(w, http.StatusOK, resp)
	})
	mux.HandleFunc("GET /v1/ops/users", func(w http.ResponseWriter, _ *http.Request) {
		users, err := h.auth.ListUsers()
		writeOpsAuth(w, http.StatusOK, map[string]any{"users": users}, err)
	})
	mux.HandleFunc("POST /v1/ops/users", h.handleCreateUser)
	mux.HandleFunc("PUT /v1/ops/users/{id}/roles", h.handleSetRoles)
	mux.HandleFunc("POST /v1/ops/users/{id}/freeze", func(w http.ResponseWriter, r *http.Request) {
		u, err := h.auth.FreezeUser(r.PathValue("id"))
		writeOpsAuth(w, http.StatusOK, u, err)
	})
	mux.HandleFunc("POST /v1/ops/users/{id}/unfreeze", func(w http.ResponseWriter, r *http.Request) {
		u, err := h.auth.UnfreezeUser(r.PathValue("id"))
		writeOpsAuth(w, http.StatusOK, u, err)
	})
	mux.HandleFunc("POST /v1/ops/users/{id}/tokens", func(w http.ResponseWriter, r *http.Request) {
		plain, info, err := h.auth.IssueToken(r.PathValue("id"))
		writeOpsAuth(w, http.StatusCreated, map[string]any{"id": info.ID, "user_id": info.UserID, "created_at": info.CreatedAt, "revoked": info.Revoked, "token": plain}, err)
	})
	mux.HandleFunc("GET /v1/ops/users/{id}/tokens", func(w http.ResponseWriter, r *http.Request) {
		tokens, err := h.auth.ListTokens(r.PathValue("id"))
		writeOpsAuth(w, http.StatusOK, map[string]any{"tokens": tokens}, err)
	})
	mux.HandleFunc("DELETE /v1/ops/users/{id}/tokens/{token_id}", h.handleRevokeToken)
	mux.HandleFunc("POST /v1/ops/oauth/grants", h.handleIssueOAuthGrant)
	mux.HandleFunc("GET /v1/ops/users/{id}/oauth/sessions", func(w http.ResponseWriter, r *http.Request) {
		sessions, err := h.auth.ListOAuthSessions(r.PathValue("id"))
		writeOpsAuth(w, http.StatusOK, map[string]any{"sessions": sessions}, err)
	})
	mux.HandleFunc("DELETE /v1/ops/users/{id}/oauth/sessions/{family_id}", func(w http.ResponseWriter, r *http.Request) {
		uid, fid := r.PathValue("id"), r.PathValue("family_id")
		writeOpsAuth(w, http.StatusOK, map[string]any{"user_id": uid, "family_id": fid, "revoked": true}, h.auth.RevokeOAuthSession(uid, fid))
	})
	mux.HandleFunc("GET /v1/ops/secrets/public-key", h.withSecrets(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"algorithm": sealAlgorithm, "public_key": base64.StdEncoding.EncodeToString(h.secrets.PublicKey())})
	}))
	mux.HandleFunc("GET /v1/ops/secrets", h.withSecrets(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string][]string{"secrets": h.secrets.ListNames()})
	}))
	mux.HandleFunc("PUT /v1/ops/secrets/{name}", h.withSecrets(h.handleSetSecret))
	mux.HandleFunc("DELETE /v1/ops/secrets/{name}", h.withSecrets(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.PathValue("name"))
		if name == "" {
			writeOpsErr(w, http.StatusBadRequest, "secret name is required")
		} else if err := h.secrets.Delete(name); err != nil {
			writeOpsErr(w, http.StatusInternalServerError, "failed to delete secret")
		} else {
			writeJSON(w, http.StatusOK, map[string]any{"name": name, "deleted": true})
		}
	}))
	mux.HandleFunc("GET /v1/ops/pipelines", h.withPipelines(func(w http.ResponseWriter, r *http.Request) {
		if pipes, err := h.pipelines.ListPipelines(r.Context()); err != nil {
			writeOpsErr(w, http.StatusInternalServerError, "failed to list pipelines")
		} else {
			writeJSON(w, http.StatusOK, map[string]any{"pipelines": pipes})
		}
	}))
	mux.HandleFunc("POST /v1/ops/pipelines/check", h.withPipelines(h.handleCheckPipeline))
	mux.HandleFunc("GET /v1/ops/pipelines/{name}", h.withPipelines(h.handleGetPipeline))
	mux.HandleFunc("PUT /v1/ops/pipelines/{name}", h.withPipelines(h.handlePushPipeline))
	mux.HandleFunc("DELETE /v1/ops/pipelines/{name}", h.withPipelines(h.handleDeletePipeline))
	mux.HandleFunc("GET /v1/ops/webhooks", h.withNotify(h.handleListWebhooks))
	mux.HandleFunc("POST /v1/ops/webhooks", h.withNotify(h.handleUpsertWebhook))
	mux.HandleFunc("PUT /v1/ops/webhooks/{id}", h.withNotify(h.handleUpsertWebhook))
	mux.HandleFunc("DELETE /v1/ops/webhooks/{id}", h.withNotify(func(w http.ResponseWriter, r *http.Request) {
		h.handleWebhookByID(w, r, "delete", h.notify.DeleteWebhook, "deleted")
	}))
	mux.HandleFunc("POST /v1/ops/webhooks/{id}/test", h.withNotify(func(w http.ResponseWriter, r *http.Request) {
		h.handleWebhookByID(w, r, "test", h.notify.TestWebhook, "ok")
	}))
	return h.requireAdmin(mux)
}

func (h *opsHandler) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if h.auth == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, "service unavailable")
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

func (h *opsHandler) withSecrets(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.secrets == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, "secret service unavailable")
			return
		}
		next(w, r)
	}
}

func (h *opsHandler) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string   `json:"name"`
		Roles []string `json:"roles"`
	}
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Name) == "" || !validRolesInput(req.Roles) {
		writeOpsErr(w, http.StatusBadRequest, "name and non-empty roles are required")
		return
	}
	u, err := h.auth.CreateUser(req.Name, req.Roles)
	writeOpsAuth(w, http.StatusCreated, u, err)
}

func (h *opsHandler) handleSetRoles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Roles []string `json:"roles"`
	}
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	if !validRolesInput(req.Roles) {
		writeOpsErr(w, http.StatusBadRequest, "non-empty roles are required")
		return
	}
	u, err := h.auth.SetRoles(r.PathValue("id"), req.Roles)
	writeOpsAuth(w, http.StatusOK, u, err)
}

func (h *opsHandler) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	userID, tokenID := r.PathValue("id"), r.PathValue("token_id")
	tokens, err := h.auth.ListTokens(userID)
	if err != nil {
		writeOpsAuth(w, http.StatusOK, nil, err)
		return
	}
	for _, tok := range tokens {
		if tok.ID == tokenID {
			writeOpsAuth(w, http.StatusOK, map[string]any{"id": tokenID, "user_id": userID, "revoked": true}, h.auth.RevokeToken(tokenID))
			return
		}
	}
	writeOpsErr(w, http.StatusNotFound, "token not found")
}

func (h *opsHandler) handleIssueOAuthGrant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		User string `json:"user"`
	}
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
		case errors.Is(err, auth.ErrOAuthAdminForbidden):
			writeOpsErr(w, http.StatusForbidden, err.Error())
		default:
			writeOpsErr(w, http.StatusInternalServerError, "internal auth error")
		}
		return
	}
	writeJSON(w, http.StatusCreated, grant)
}

func (h *opsHandler) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	var req struct {
		Sealed string `json:"sealed"`
	}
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
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

func decodeOpsJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, opsMaxBodyBytes)).Decode(dst); err != nil {
		writeOpsErr(w, http.StatusBadRequest, "invalid json body")
		return false
	}
	return true
}

func validRolesInput(roles []string) bool {
	return len(roles) > 0 && !slices.ContainsFunc(roles, func(r string) bool { return strings.TrimSpace(r) == "" })
}
func writeOpsErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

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
