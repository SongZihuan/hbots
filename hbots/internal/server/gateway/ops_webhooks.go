package gateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/notify"
)

type opsWebhookDTO struct {
	ID          string    `json:"id"`
	Target      string    `json:"target"`
	URL         string    `json:"url"`
	HasSecret   bool      `json:"has_secret"`
	Enabled     bool      `json:"enabled"`
	HeaderNames []string  `json:"header_names"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func toWebhookDTO(info notify.WebhookInfo) opsWebhookDTO {
	if info.HeaderNames == nil {
		info.HeaderNames = []string{}
	}
	return opsWebhookDTO{info.ID, info.Target, info.URL, info.HasSecret, info.Enabled, info.HeaderNames, info.CreatedAt, info.UpdatedAt}
}

func (h *opsHandler) withNotify(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.notify == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, "notify service unavailable")
			return
		}
		next(w, r)
	}
}

func (h *opsHandler) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	items, err := h.notify.ListWebhooks(r.Context())
	if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to list webhooks")
		return
	}
	out := make([]opsWebhookDTO, len(items))
	for i, item := range items {
		out[i] = toWebhookDTO(item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": out})
}

func (h *opsHandler) handleUpsertWebhook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID, Target, URL, Secret string
		ClearSecret             bool              `json:"clear_secret"`
		Headers                 map[string]string `json:"headers"`
		Enabled                 *bool             `json:"enabled"`
	}
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	id := strings.TrimSpace(req.ID)
	if pathID := strings.TrimSpace(r.PathValue("id")); pathID != "" {
		if id != "" && id != pathID {
			writeOpsErr(w, http.StatusBadRequest, "webhook id in body does not match path")
			return
		}
		id = pathID
	}
	var hdrs map[string]string
	if req.Headers != nil {
		hdrs = make(map[string]string, len(req.Headers))
		for k, v := range req.Headers {
			if k = strings.TrimSpace(k); k == "" {
				writeOpsErr(w, http.StatusBadRequest, "header name must not be empty")
				return
			}
			hdrs[k] = v
		}
	}
	var existing notify.WebhookInfo
	existed := false
	if id == "" {
		var buf [16]byte
		_, _ = rand.Read(buf[:])
		id = hex.EncodeToString(buf[:])
	} else if cur, err := h.notify.GetWebhook(r.Context(), id); err == nil {
		existing, existed = cur, true
	} else if !errors.Is(err, notify.ErrWebhookNotFound) {
		writeOpsErr(w, http.StatusInternalServerError, "failed to load webhook")
		return
	}
	enabled, target, rawURL := true, strings.TrimSpace(req.Target), strings.TrimSpace(req.URL)
	if existed {
		enabled = existing.Enabled
		target = cmp.Or(target, existing.Target)
		rawURL = cmp.Or(rawURL, existing.URL)
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	info, err := h.notify.UpsertWebhook(r.Context(), notify.WebhookInput{
		ID: id, Target: target, URL: rawURL, Secret: req.Secret, ClearSecret: req.ClearSecret, Headers: hdrs, Enabled: enabled,
	})
	if err != nil {
		writeWebhookErr(w, err, "save")
		return
	}
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	writeJSON(w, status, toWebhookDTO(info))
}

func (h *opsHandler) handleWebhookByID(w http.ResponseWriter, r *http.Request, op string, fn func(context.Context, string) error, okKey string) {
	if id := strings.TrimSpace(r.PathValue("id")); id == "" {
		writeOpsErr(w, http.StatusBadRequest, "webhook id is required")
	} else if err := fn(r.Context(), id); err != nil {
		writeWebhookErr(w, err, op)
	} else {
		writeJSON(w, http.StatusOK, map[string]any{"id": id, okKey: true})
	}
}

func writeWebhookErr(w http.ResponseWriter, err error, op string) {
	msg := err.Error()
	switch {
	case errors.Is(err, notify.ErrWebhookNotFound):
		writeOpsErr(w, http.StatusNotFound, "webhook not found")
	case errors.Is(err, notify.ErrWebhookKeyRequired):
		writeOpsErr(w, http.StatusBadRequest, msg)
	case op == "save" && strings.HasPrefix(msg, "secret:"):
		writeOpsErr(w, http.StatusBadRequest, "invalid webhook secret format")
	case op == "save" && (strings.Contains(msg, "target must be") || strings.Contains(msg, "url must be") || strings.Contains(msg, "mutually exclusive") || strings.Contains(msg, "webhook id is required")):
		writeOpsErr(w, http.StatusBadRequest, msg)
	case op == "test" && strings.HasPrefix(msg, "webhook status "):
		writeOpsErr(w, http.StatusBadGateway, "webhook test delivery failed: "+msg)
	case op == "test":
		writeOpsErr(w, http.StatusBadGateway, "webhook test delivery failed")
	default:
		writeOpsErr(w, http.StatusInternalServerError, "failed to "+op+" webhook")
	}
}
