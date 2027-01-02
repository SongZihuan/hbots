package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/common/gateapi"
)

// newRESTHandler 装配 /v1/command 与 /v1/query 执行面 HTTP 处理器。
func newRESTHandler(g Gate, authSvc TokenExchanger, publicURL string, ready func() bool) http.Handler {
	mux := http.NewServeMux()
	handle := func(isCommand bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if (ready != nil && !ready()) || g == nil {
				writeJSON(w, http.StatusServiceUnavailable, gateapi.ErrorResponse{Error: ServiceNotReadyMessage})
				return
			}
			secrets := extractSecrets(r)
			var user *auth.User
			if rawToken := secrets["token"]; rawToken != "" {
				delete(secrets, "token")
				var err error
				if authSvc != nil {
					user, err = authSvc.AuthenticateExternalToken(rawToken, publicURL)
				}
				if err != nil || user == nil {
					writeJSON(w, http.StatusUnauthorized, gateapi.ErrorResponse{Error: "unauthorized"})
					return
				}
			}
			var body gateapi.ExecuteRequest
			dec := json.NewDecoder(r.Body)
			dec.UseNumber()
			if err := dec.Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, gateapi.ErrorResponse{Error: "invalid json body"})
				return
			}
			if user != nil {
				encoded, err := authSvc.SignPipelineContext(*user, body.Pipeline, body.Inputs)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, gateapi.ErrorResponse{Error: err.Error()})
					return
				}
				secrets["token"] = encoded
			}
			execReq := botgate.ExecuteRequest{PipelineName: body.Pipeline, Inputs: body.Inputs, Secrets: secrets}
			var (
				res *botgate.ExecuteResult
				err error
			)
			if isCommand {
				res, err = g.Command(r.Context(), execReq)
			} else {
				res, err = g.Query(r.Context(), execReq)
			}
			if err != nil {
				writeError(w, err)
				return
			}
			status := http.StatusOK
			if isCommand && (res.Status == botgate.RunPending || res.Status == botgate.RunRunning || res.Status == botgate.RunWaiting) {
				status = http.StatusAccepted
			}
			writeJSON(w, status, gateapi.ExecuteResponse{
				RunID:  res.RunID,
				Status: string(res.Status),
				Output: res.Output,
			})
		}
	}
	mux.HandleFunc("POST /v1/command", handle(true))
	mux.HandleFunc("POST /v1/query", handle(false))
	return mux
}

// extractSecrets 从请求头与查询参数提取令牌及签名凭据。
func extractSecrets(r *http.Request) map[string]string {
	secrets := map[string]string{}
	token := parseBearerToken(r.Header.Get("Authorization"))
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token != "" {
		secrets["token"] = token
	}
	if sig := r.Header.Get("X-Signature"); sig != "" {
		secrets["signature"] = sig
	}
	if sig256 := r.Header.Get("X-Hub-Signature-256"); sig256 != "" {
		secrets["hub_signature_256"] = sig256
	}
	if len(secrets) == 0 {
		return nil
	}
	return secrets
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

// writeJSON 以指定状态码写入 JSON 响应体。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError 将 BotGate 哨兵错误映射为对应的 HTTP 状态码与 JSON 错误体。
func writeError(w http.ResponseWriter, err error) {
	if errors.Is(err, botgate.ErrInvalidState) {
		writeJSON(w, http.StatusServiceUnavailable, gateapi.ErrorResponse{Error: ServiceNotReadyMessage})
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, botgate.ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, botgate.ErrForbidden), errors.Is(err, botgate.ErrGuardDenied):
		status = http.StatusForbidden
	case errors.Is(err, botgate.ErrCallLimitExceeded):
		status = http.StatusTooManyRequests
	case errors.Is(err, botgate.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, botgate.ErrInvalidKind):
		status = http.StatusBadRequest
	}
	writeJSON(w, status, gateapi.ErrorResponse{Error: err.Error()})
}
