package service_test

import (
	"testing"

	auth "github.com/SongZihuan/hbots/auth/internal/service"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (auth.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (auth.Config{DBPath: "   "}).Validate(); err == nil {
		t.Fatal("expected blank db_path to fail Validate")
	}
	if err := (auth.Config{DBPath: "./data/auth.db"}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}
