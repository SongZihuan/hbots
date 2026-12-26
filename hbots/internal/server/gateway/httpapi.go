package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
)

// Gate is the consumer-defined inbound interface required by the REST handler.
type Gate interface {
	Command(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
	Query(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
}

// TokenExchanger authenticates external credentials and signs request-bound hbsc1: contexts.
type TokenExchanger interface {
	AuthenticateExternalToken(plain, oauthPublicURL string) (*auth.User, error)
	SignPipelineContext(user auth.User, pipeline string, inputs map[string]any) (string, error)
}

type executePayload struct {
	Pipeline string         `json:"pipeline"`
	Inputs   map[string]any `json:"inputs"`
}

func newRESTHandler(g Gate, authSvc TokenExchanger, publicURL string) http.Handler {
	mux := http.NewServeMux()
	handle := func(exec func(context.Context, botgate.ExecuteRequest) (*botgate.ExecuteResult, error), allowAccepted bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			secrets := extractSecrets(r)
			var user *auth.User
			if rawToken := secrets["token"]; rawToken != "" {
				delete(secrets, "token")
				var err error
				if authSvc != nil {
					user, err = authSvc.AuthenticateExternalToken(rawToken, publicURL)
				}
				if err != nil || user == nil {
					writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
					return
				}
			}
			var body executePayload
			dec := json.NewDecoder(r.Body)
			dec.UseNumber()
			if err := dec.Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
				return
			}
			if user != nil {
				encoded, err := authSvc.SignPipelineContext(*user, body.Pipeline, body.Inputs)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				secrets["token"] = encoded
			}
			res, err := exec(r.Context(), botgate.ExecuteRequest{PipelineName: body.Pipeline, Inputs: body.Inputs, Secrets: secrets})
			if err != nil {
				writeError(w, err)
				return
			}
			status := http.StatusOK
			if allowAccepted && (res.Status == botgate.RunPending || res.Status == botgate.RunRunning || res.Status == botgate.RunWaiting) {
				status = http.StatusAccepted
			}
			writeJSON(w, status, res)
		}
	}
	mux.HandleFunc("POST /v1/command", handle(g.Command, true))
	mux.HandleFunc("POST /v1/query", handle(g.Query, false))
	return mux
}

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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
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
	case errors.Is(err, botgate.ErrInvalidState):
		status = http.StatusConflict
	case errors.Is(err, botgate.ErrInvalidKind):
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
