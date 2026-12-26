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

// TokenExchanger exchanges a raw bearer token for a short-lived signed context.
type TokenExchanger interface {
	ExchangeSignedContext(rawToken string) (string, error)
}

type executePayload struct {
	Pipeline string         `json:"pipeline"`
	Inputs   map[string]any `json:"inputs"`
}

func newRESTHandler(g Gate, ex TokenExchanger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/command", func(w http.ResponseWriter, r *http.Request) {
		secrets, status, msg := exchangeRequestSecrets(r, ex)
		if status != 0 {
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		var body executePayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
			return
		}
		res, err := g.Command(r.Context(), botgate.ExecuteRequest{
			PipelineName: body.Pipeline,
			Inputs:       body.Inputs,
			Secrets:      secrets,
		})
		if err != nil {
			writeError(w, err)
			return
		}
		code := http.StatusOK
		if res.Status == botgate.RunPending || res.Status == botgate.RunRunning || res.Status == botgate.RunWaiting {
			code = http.StatusAccepted
		}
		writeJSON(w, code, res)
	})
	mux.HandleFunc("POST /v1/query", func(w http.ResponseWriter, r *http.Request) {
		secrets, status, msg := exchangeRequestSecrets(r, ex)
		if status != 0 {
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		var body executePayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
			return
		}
		res, err := g.Query(r.Context(), botgate.ExecuteRequest{
			PipelineName: body.Pipeline,
			Inputs:       body.Inputs,
			Secrets:      secrets,
		})
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	return mux
}

func exchangeRequestSecrets(r *http.Request, ex TokenExchanger) (map[string]string, int, string) {
	secrets := extractWebhookSecrets(r)
	rawToken := extractRequestToken(r)
	if rawToken == "" {
		return secrets, 0, ""
	}
	if ex == nil {
		return nil, http.StatusServiceUnavailable, auth.ErrSigningKeyRequired.Error()
	}
	signed, err := ex.ExchangeSignedContext(rawToken)
	if errors.Is(err, auth.ErrSigningKeyRequired) {
		return nil, http.StatusServiceUnavailable, auth.ErrSigningKeyRequired.Error()
	}
	if err != nil {
		return nil, http.StatusUnauthorized, "unauthorized"
	}
	if secrets == nil {
		secrets = map[string]string{}
	}
	secrets[auth.SignedContextSecretKey] = signed
	secrets["token"] = signed
	return secrets, 0, ""
}

func extractRequestToken(r *http.Request) string {
	token := parseBearerToken(r.Header.Get("Authorization"))
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	return token
}

func extractWebhookSecrets(r *http.Request) map[string]string {
	var secrets map[string]string
	set := func(k, v string) {
		if v == "" {
			return
		}
		if secrets == nil {
			secrets = map[string]string{}
		}
		secrets[k] = v
	}
	set("signature", r.Header.Get("X-Signature"))
	set("hub_signature_256", r.Header.Get("X-Hub-Signature-256"))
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
	case errors.Is(err, botgate.ErrUnauthorized), isCredentialGuardError(err):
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

func isCredentialGuardError(err error) bool {
	if !errors.Is(err, botgate.ErrGuardDenied) {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "lacks role") || strings.Contains(lower, "not in allowed list") {
		return false
	}
	for _, seg := range strings.Split(lower, ":") {
		switch strings.TrimSpace(seg) {
		case "unauthorized", "token is required", "invalid signed context", "signed context expired":
			return true
		}
	}
	return false
}
