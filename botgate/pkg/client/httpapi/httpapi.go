package httpapi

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

const (
	// DefaultBaseURL is the default BotGate HTTP server address.
	DefaultBaseURL = "http://127.0.0.1:8080"
	// DefaultTimeout is the default HTTP request timeout.
	DefaultTimeout = 30 * time.Second
)

// Config configures a protocol-level BotGate HTTP client.
type Config struct {
	BaseURL    string
	Token      string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// Client is a protocol-level HTTP client for BotGate's /v1/* endpoints.
// It has zero dependency on CLI flags, demo conventions, or specific pipeline names.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// Response holds the raw HTTP response returned by the BotGate server.
type Response struct {
	StatusCode int
	Body       []byte
}

// PrettyJSON returns an indented JSON string when Body is valid JSON,
// otherwise it returns Body as a plain string.
func (r *Response) PrettyJSON() string {
	if r == nil {
		return ""
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, r.Body, "", "  ") == nil {
		return pretty.String()
	}
	return string(r.Body)
}

// Decode unmarshals the JSON response body into v.
func (r *Response) Decode(v any) error {
	if r == nil {
		return fmt.Errorf("nil response")
	}
	return json.Unmarshal(r.Body, v)
}

// APIError is returned when the BotGate server responds with HTTP status >= 400.
type APIError struct {
	StatusCode int
	Body       []byte
}

func (e *APIError) Error() string {
	return fmt.Sprintf("server returned HTTP %d", e.StatusCode)
}

// New constructs a Client from cfg, applying sensible defaults for BaseURL and Timeout.
func New(cfg Config) *Client {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	hc := cfg.HTTPClient
	if hc == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{
		baseURL:    baseURL,
		token:      cfg.Token,
		httpClient: hc,
	}
}

// WithToken returns a shallow copy of Client authenticated with token.
func (c *Client) WithToken(token string) *Client {
	cp := *c
	cp.token = token
	return &cp
}

// Command executes a Command pipeline via POST /v1/command.
func (c *Client) Command(ctx context.Context, pipeline string, inputs map[string]any) (*Response, error) {
	return c.doJSON(ctx, http.MethodPost, "/v1/command", true, map[string]any{
		"pipeline": pipeline,
		"inputs":   inputs,
	})
}

// Query executes a read-only Query pipeline via POST /v1/query.
func (c *Client) Query(ctx context.Context, pipeline string, inputs map[string]any) (*Response, error) {
	return c.doJSON(ctx, http.MethodPost, "/v1/query", true, map[string]any{
		"pipeline": pipeline,
		"inputs":   inputs,
	})
}

// Healthz checks server liveness via GET /healthz.
func (c *Client) Healthz(ctx context.Context) (*Response, error) {
	return c.doJSON(ctx, http.MethodGet, "/healthz", false, nil)
}

func (c *Client) doJSON(ctx context.Context, method, path string, withAuth bool, payload any) (*Response, error) {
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

	out := &Response{
		StatusCode: resp.StatusCode,
		Body:       respBytes,
	}
	if resp.StatusCode >= 400 {
		return out, &APIError{
			StatusCode: resp.StatusCode,
			Body:       respBytes,
		}
	}
	return out, nil
}
