package webhook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	"github.com/SongZihuan/hbots/botgate/pkg/services/webhook"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestWebhookGatewayForwardsToCoreCommand(t *testing.T) {
	var (
		gotPath string
		gotBody map[string]any
	)
	coreClient := httpapi.New(httpapi.Config{
		BaseURL: "http://core.local",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotPath = r.URL.Path
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"status":"completed","output":{"matched":1}}`)),
				}, nil
			}),
		},
	})

	gw := webhook.NewGateway(coreClient)
	mux := http.NewServeMux()
	mux.Handle("/webhook/", http.StripPrefix("/webhook", gw.Handler()))

	gwClient := webhook.NewClient("http://demo.local/webhook", &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	})

	resp, err := gwClient.Emit(context.Background(), "webhook.customer_replied", "thread-1", map[string]any{"msg": "yes"})
	if err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status: %d", resp.StatusCode)
	}
	if gotPath != "/v1/command" {
		t.Fatalf("expected forward to /v1/command, got %q", gotPath)
	}
	if gotBody["pipeline"] != webhook.DefaultPipeline {
		t.Fatalf("expected pipeline %q, got %+v", webhook.DefaultPipeline, gotBody)
	}
	inputs, _ := gotBody["inputs"].(map[string]any)
	if inputs["event"] != "webhook.customer_replied" || inputs["match_key"] != "thread-1" {
		t.Fatalf("unexpected forwarded inputs: %+v", inputs)
	}
}

func TestWebhookGatewaySignatureVerificationAndCustomPipeline(t *testing.T) {
	const sharedSecret = "whsec_test_secret"

	var (
		gotPipeline string
		gotAuth     string
	)
	coreClient := httpapi.New(httpapi.Config{
		BaseURL: "http://core.local",
		Token:   "bg_webhook_tok",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotAuth = r.Header.Get("Authorization")
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				gotPipeline, _ = body["pipeline"].(string)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"status":"completed","output":{"matched":1}}`)),
				}, nil
			}),
		},
	})

	gw := webhook.NewGateway(coreClient, webhook.GatewayConfig{
		PipelineName: "custom.webhook.emit",
		Secret:       sharedSecret,
	})
	mux := http.NewServeMux()
	mux.Handle("/webhook/", http.StripPrefix("/webhook", gw.Handler()))

	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Result(), nil
	})

	// 1. Missing signature must return 401.
	unsignedClient := webhook.NewClient("http://demo.local/webhook", &http.Client{Transport: transport})
	_, err := unsignedClient.Emit(context.Background(), "webhook.ping", "k1", map[string]any{"a": 1})
	var apiErr *httpapi.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing signature, got err=%v", err)
	}

	// 2. Wrong signature must return 401.
	badClient := webhook.NewClient("http://demo.local/webhook", &http.Client{Transport: transport}).WithSecret("wrong_secret")
	_, err = badClient.Emit(context.Background(), "webhook.ping", "k1", map[string]any{"a": 1})
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got err=%v", err)
	}

	// 3. Valid signature succeeds and forwards with token to custom pipeline.
	signedClient := webhook.NewClient("http://demo.local/webhook", &http.Client{Transport: transport}).WithSecret(sharedSecret)
	resp, err := signedClient.Emit(context.Background(), "webhook.ping", "k1", map[string]any{"a": 1})
	if err != nil {
		t.Fatalf("signed Emit failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPipeline != "custom.webhook.emit" {
		t.Fatalf("expected custom.webhook.emit, got %q", gotPipeline)
	}
	if gotAuth != "Bearer bg_webhook_tok" {
		t.Fatalf("expected forwarded Bearer token, got %q", gotAuth)
	}
}
