package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultGatewayURL = "http://127.0.0.1:8080"

// httpClient is a minimal BotGate HTTP protocol client. The human client talks
// to the gateway over /v1/query, /v1/command, and /healthz only.
type httpClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

type httpResponse struct {
	StatusCode int
	Body       []byte
}

type apiError struct {
	StatusCode int
	Body       []byte
}

func (e *apiError) Error() string {
	return fmt.Sprintf("server returned HTTP %d", e.StatusCode)
}

func newHTTPClient(baseURL, token string, timeout time.Duration) *httpClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = defaultGatewayURL
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &httpClient{
		baseURL:    baseURL,
		token:      token,
		httpClient: &http.Client{Timeout: timeout},
	}
}

func (c *httpClient) Command(ctx context.Context, pipeline string, inputs map[string]any) (*httpResponse, error) {
	return c.doJSON(ctx, http.MethodPost, "/v1/command", true, map[string]any{
		"pipeline": pipeline,
		"inputs":   inputs,
	})
}

func (c *httpClient) Query(ctx context.Context, pipeline string, inputs map[string]any) (*httpResponse, error) {
	return c.doJSON(ctx, http.MethodPost, "/v1/query", true, map[string]any{
		"pipeline": pipeline,
		"inputs":   inputs,
	})
}

func (c *httpClient) Healthz(ctx context.Context) (*httpResponse, error) {
	return c.doJSON(ctx, http.MethodGet, "/healthz", false, nil)
}

func (c *httpClient) doJSON(ctx context.Context, method, path string, withAuth bool, payload any) (*httpResponse, error) {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withAuth && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	out := &httpResponse{
		StatusCode: resp.StatusCode,
		Body:       respBytes,
	}
	if resp.StatusCode >= 400 {
		return out, &apiError{
			StatusCode: resp.StatusCode,
			Body:       respBytes,
		}
	}
	return out, nil
}

func (r *httpResponse) Decode(v any) error {
	if r == nil {
		return fmt.Errorf("nil response")
	}
	return json.Unmarshal(r.Body, v)
}

type executeResult struct {
	Output map[string]any `json:"output,omitempty"`
}
