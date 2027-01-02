package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestClientEndpoints(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotAuth   string
		gotBody   map[string]any
	)

	hc := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotBody = nil
			if r.Body != nil {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
			}

			if r.URL.Path == "/v1/query" && gotAuth == "Bearer bad" {
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"error":"unauthorized"}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(`{"status":"completed","output":{"ok":true}}`)),
			}, nil
		}),
	}

	c := gateway.New(gateway.Config{
		BaseURL:    "http://botgate.local",
		Token:      "tok_123",
		HTTPClient: hc,
	})

	ctx := context.Background()

	resp, err := c.Command(ctx, "quick-echo", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatalf("Command failed: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/command" || gotAuth != "Bearer tok_123" {
		t.Fatalf("unexpected Command request: method=%s path=%s auth=%s", gotMethod, gotPath, gotAuth)
	}
	if gotBody["pipeline"] != "quick-echo" {
		t.Fatalf("unexpected Command payload: %+v", gotBody)
	}
	execRes, err := resp.DecodeExecute()
	if err != nil || execRes.Status != "completed" || execRes.Output["ok"] != true {
		t.Fatalf("unexpected execute result: %+v err=%v", execRes, err)
	}

	resp, err = c.WithToken("bad").Query(ctx, "auth.me", nil)
	var apiErr *gateway.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 APIError, got err=%v", err)
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected non-nil response on APIError, got %+v", resp)
	}
}
