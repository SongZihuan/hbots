package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
)

const (
	// DefaultPipeline is the default BotGate pipeline invoked by Gateway on inbound webhooks.
	DefaultPipeline = "webhook.emit"
	// SignatureHeader is the HTTP header carrying the HMAC-SHA256 payload signature ("sha256=<hex>").
	SignatureHeader = "X-Webhook-Signature"
)

// GatewayConfig configures inbound signature verification and target BotGate pipeline routing.
type GatewayConfig struct {
	PipelineName string
	Secret       string
}

// Gateway receives inbound external webhooks (POST /{event}), optionally verifies HMAC-SHA256
// signatures, and translates them into BotGate `Command(PipelineName)` calls via pkg/client/httpapi.
type Gateway struct {
	botgate      *httpapi.Client
	pipelineName string
	secret       string
}

// NewGateway constructs a Webhook Gateway forwarding events to botgateClient.
func NewGateway(botgateClient *httpapi.Client, cfgs ...GatewayConfig) *Gateway {
	pipelineName := DefaultPipeline
	var secret string
	if len(cfgs) > 0 {
		if name := strings.TrimSpace(cfgs[0].PipelineName); name != "" {
			pipelineName = name
		}
		secret = cfgs[0].Secret
	}
	return &Gateway{
		botgate:      botgateClient,
		pipelineName: pipelineName,
		secret:       secret,
	}
}

// SignPayload returns the HMAC-SHA256 signature header value ("sha256=<hex>") for payload.
func SignPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature validates a "sha256=<hex>" HMAC-SHA256 signature against secret and payload.
func VerifySignature(secret string, payload []byte, signature string) bool {
	if secret == "" {
		return true
	}
	rawSig, ok := strings.CutPrefix(strings.TrimSpace(signature), "sha256=")
	if !ok {
		return false
	}
	gotMAC, err := hex.DecodeString(rawSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return hmac.Equal(gotMAC, mac.Sum(nil))
}

// Handler returns an http.Handler serving `POST /{event}`.
// Mount it under a prefix (e.g. `mux.Handle("/webhook/", http.StripPrefix("/webhook", gw.Handler()))`).
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{event}", g.handleEvent)
	return mux
}

func (g *Gateway) handleEvent(w http.ResponseWriter, r *http.Request) {
	eventName := r.PathValue("event")
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read request body"})
		return
	}
	if g.secret != "" && !VerifySignature(g.secret, rawBody, r.Header.Get(SignatureHeader)) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
		return
	}

	var body struct {
		MatchKey string         `json:"match_key"`
		Payload  map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}

	res, err := g.botgate.Command(r.Context(), g.pipelineName, map[string]any{
		"event":     eventName,
		"match_key": body.MatchKey,
		"payload":   body.Payload,
	})
	if err != nil {
		var apiErr *httpapi.APIError
		if errors.As(err, &apiErr) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(apiErr.StatusCode)
			_, _ = w.Write(apiErr.Body)
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	_, _ = w.Write(res.Body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Client sends webhook events to a Webhook Gateway (e.g. http://127.0.0.1:8081/webhook).
type Client struct {
	baseURL    string
	secret     string
	httpClient *http.Client
}

// NewClient constructs a Webhook Gateway client targeting baseURL.
func NewClient(baseURL string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: hc,
	}
}

// WithSecret configures the HMAC-SHA256 shared secret used to sign outbound requests.
func (c *Client) WithSecret(secret string) *Client {
	c.secret = secret
	return c
}

// Emit sends POST <baseURL>/<eventName> with match_key and payload.
func (c *Client) Emit(ctx context.Context, eventName, matchKey string, payload map[string]any) (*httpapi.Response, error) {
	raw, err := json.Marshal(map[string]any{
		"match_key": matchKey,
		"payload":   payload,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+url.PathEscape(eventName), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		req.Header.Set(SignatureHeader, SignPayload(c.secret, raw))
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", req.URL.String(), err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	res := &httpapi.Response{
		StatusCode: resp.StatusCode,
		Body:       body,
	}
	if resp.StatusCode >= 400 {
		return res, &httpapi.APIError{
			StatusCode: resp.StatusCode,
			Body:       body,
		}
	}
	return res, nil
}
