package http_test

import (
	"testing"
	"time"

	outhttp "github.com/SongZihuan/hbots/http"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (outhttp.Config{Timeout: -time.Second}).Validate(); err == nil {
		t.Fatal("expected negative timeout to fail Validate")
	}
	if err := (outhttp.Config{MaxResponseBytes: -1}).Validate(); err == nil {
		t.Fatal("expected negative max_response_bytes to fail Validate")
	}
	if err := (outhttp.Config{}).Validate(); err != nil {
		t.Fatalf("zero Config.Validate: %v", err)
	}
	if err := (outhttp.Config{Timeout: 30 * time.Second, MaxResponseBytes: 1 << 20}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}
