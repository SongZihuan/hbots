package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/SongZihuan/hbots/auth"
)

const (
	// RegistrationPath is the RFC 7591 dynamic client registration endpoint path.
	RegistrationPath         = "/oauth/register"
	maxRegistrationBodyBytes = 64 << 10
)

// Client is an alias for auth.OAuthClient.
type Client = auth.OAuthClient

// RegisterRegistrationRoute mounts POST /oauth/register on mux.
func RegisterRegistrationRoute(mux *http.ServeMux, authSvc *auth.Service) {
	mux.HandleFunc(RegistrationPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxRegistrationBodyBytes+1))
		if err != nil || len(raw) > maxRegistrationBodyBytes {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_client_metadata", "请求体无效或超过 64 KiB 上限")
			return
		}
		var req auth.OAuthClient
		if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &req) != nil {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_client_metadata", "请求体必须是合法 JSON 对象")
			return
		}
		if authSvc == nil {
			writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "服务端尚未就绪")
			return
		}
		c, err := authSvc.RegisterOAuthClient(req)
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrOAuthInvalidRedirectURI):
				writeOAuthErr(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			case errors.Is(err, auth.ErrOAuthInvalidClientMetadata):
				writeOAuthErr(w, http.StatusBadRequest, "invalid_client_metadata", err.Error())
			default:
				writeOAuthErr(w, http.StatusInternalServerError, "server_error", "保存客户端元数据失败")
			}
			return
		}
		writeJSONStatus(w, http.StatusCreated, c)
	})
}

func writeOAuthErr(w http.ResponseWriter, status int, code, desc string) {
	writeJSONStatus(w, status, map[string]string{"error": code, "error_description": desc})
}
