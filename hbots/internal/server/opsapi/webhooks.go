package opsapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/notify"
)

// toWebhookDTO 将 notify.WebhookInfo 转换为 Ops 传输对象。
func toWebhookDTO(info notify.WebhookInfo) commonopsapi.Webhook {
	headerNames := info.HeaderNames
	if headerNames == nil {
		headerNames = []string{}
	}
	return commonopsapi.Webhook{
		ID:               info.ID,
		Target:           info.Target,
		URL:              info.URL,
		HasSecret:        info.HasSecret,
		Enabled:          info.Enabled,
		HeaderNames:      headerNames,
		Format:           info.Format,
		TelegramChatID:   info.TelegramChatID,
		TelegramKeyboard: info.TelegramKeyboard,
		CreatedAt:        info.CreatedAt,
		UpdatedAt:        info.UpdatedAt,
	}
}

// withNotify 中间件确保通知子系统已装配。
func (h *opsHandler) withNotify(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.notify == nil {
			writeOpsErr(w, http.StatusServiceUnavailable, "notify service unavailable")
		} else {
			next(w, r)
		}
	}
}

// handleListWebhooks 处理 GET /v1/ops/webhooks 脱敏列表查询。
func (h *opsHandler) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	items, err := h.notify.ListWebhooks(r.Context())
	if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to list webhooks")
		return
	}
	out := make([]commonopsapi.Webhook, len(items))
	for i, item := range items {
		out[i] = toWebhookDTO(item)
	}
	writeJSON(w, http.StatusOK, commonopsapi.WebhookListResponse{Webhooks: out})
}

// handleUpsertWebhook 处理 POST/PUT /v1/ops/webhooks 创建或更新请求。
func (h *opsHandler) handleUpsertWebhook(w http.ResponseWriter, r *http.Request) {
	var req commonopsapi.WebhookUpsertRequest
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	id, updateOnly := strings.TrimSpace(req.ID), r.Method == http.MethodPut
	if updateOnly {
		pathID := strings.TrimSpace(r.PathValue("id"))
		if id != "" && id != pathID {
			writeOpsErr(w, http.StatusBadRequest, "webhook id in body does not match path")
			return
		}
		id = pathID
	} else if id == "" {
		var buf [16]byte
		_, _ = rand.Read(buf[:])
		id = hex.EncodeToString(buf[:])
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
	in := notify.WebhookInput{
		ID: id, Target: req.Target, URL: req.URL, Secret: req.Secret, ClearSecret: req.ClearSecret,
		Headers: hdrs, Format: req.Format, TelegramChatID: req.TelegramChatID, TelegramKeyboard: req.TelegramKeyboard,
		Enabled: req.Enabled != nil && *req.Enabled, KeepEnabled: req.Enabled == nil, UpdateOnly: updateOnly,
	}
	info, created, err := h.notify.SaveWebhook(r.Context(), in)
	if err != nil {
		writeWebhookErr(w, err, "save")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, toWebhookDTO(info))
}

// handleWebhookByID 统一处理按 ID 删除或触发测试投递的 Webhook 操作。
func (h *opsHandler) handleWebhookByID(w http.ResponseWriter, r *http.Request, op string, fn func(context.Context, string) error, isTest bool) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeOpsErr(w, http.StatusBadRequest, "webhook id is required")
		return
	}
	if err := fn(r.Context(), id); err != nil {
		writeWebhookErr(w, err, op)
		return
	}
	if isTest {
		writeJSON(w, http.StatusOK, commonopsapi.WebhookTestResponse{ID: id, OK: true})
		return
	}
	writeJSON(w, http.StatusOK, commonopsapi.WebhookDeleteResponse{ID: id, Deleted: true})
}

// writeWebhookErr 将通知 Webhook 错误映射为对应的 HTTP 状态码与提示文案。
func writeWebhookErr(w http.ResponseWriter, err error, op string) {
	msg := err.Error()
	switch {
	case errors.Is(err, notify.ErrWebhookNotFound):
		writeOpsErr(w, http.StatusNotFound, "webhook not found")
	case errors.Is(err, notify.ErrWebhookKeyRequired):
		writeOpsErr(w, http.StatusBadRequest, msg)
	case op == "save" && strings.HasPrefix(msg, "secret:"):
		writeOpsErr(w, http.StatusBadRequest, "签名密钥格式无效：仅支持 Standard Webhooks 格式（whsec_... 或标准 base64）；若接收端使用静态认证头（如 Authorization: Bearer ... 或 X-Webhook-Secret），请改用 --header 传入")
	case op == "save" && (strings.Contains(msg, "target must be") || strings.Contains(msg, "url must be") || strings.Contains(msg, "mutually exclusive") || strings.Contains(msg, "webhook id is required") || strings.Contains(msg, "{secret}") || strings.Contains(msg, "telegram") || strings.Contains(msg, "format must")):
		writeOpsErr(w, http.StatusBadRequest, msg)
	case op == "test" && strings.HasPrefix(msg, "webhook status "):
		writeOpsErr(w, http.StatusBadGateway, "webhook test delivery failed: "+msg)
	case op == "test":
		writeOpsErr(w, http.StatusBadGateway, "webhook test delivery failed")
	default:
		writeOpsErr(w, http.StatusInternalServerError, "failed to "+op+" webhook")
	}
}
