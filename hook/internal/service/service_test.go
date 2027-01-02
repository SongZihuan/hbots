package service_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hook/internal/service"
	_ "modernc.org/sqlite"
)

func TestPersistFailureDoesNotReturnOK(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hook.db")
	svc, err := service.New(service.Config{
		DBPath: dbPath,
		Endpoints: []service.Endpoint{{
			Name: "telegram", SecretHeader: "X-Telegram-Bot-Api-Secret-Token",
			SecretName: "telegram_webhook_secret", DedupPath: "update_id", Pipeline: "hook.telegram",
		}},
		Secrets: secretMap{"telegram_webhook_secret": "secret"},
		Runner:  func(context.Context, string, map[string]any) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE hook_events`); err != nil {
		t.Fatalf("drop hook_events: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/telegram", strings.NewReader(`{"update_id":3}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code < 500 {
		t.Fatalf("persist failure status = %d, want 5xx", rec.Code)
	}
}

type secretMap map[string]string

func (s secretMap) Get(_ context.Context, key string) (string, error) {
	return s[key], nil
}
