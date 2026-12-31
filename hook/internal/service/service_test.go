package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistFailureDoesNotReturnOK(t *testing.T) {
	svc, err := New(Config{
		DBPath: filepath.Join(t.TempDir(), "inbound.db"),
		Endpoints: []Endpoint{{
			Name: "telegram", SecretHeader: "X-Telegram-Bot-Api-Secret-Token",
			SecretName: "telegram_webhook_secret", DedupPath: "update_id", Pipeline: "inbound.telegram",
		}},
		Secrets: secretMap{"telegram_webhook_secret": "secret"},
		Runner:  func(context.Context, string, map[string]any) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	svc.mu.Lock()
	_ = svc.db.Close()
	svc.db = nil
	svc.mu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/telegram", strings.NewReader(`{"update_id":3}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK || rec.Code < 500 {
		t.Fatalf("persist failure status = %d, want 5xx", rec.Code)
	}
}

type secretMap map[string]string

func (s secretMap) Get(_ context.Context, key string) (string, error) {
	return s[key], nil
}
