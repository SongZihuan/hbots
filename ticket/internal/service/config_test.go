package service_test

import (
	"testing"

	ticket "github.com/SongZihuan/hbots/ticket/internal/service"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (ticket.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (ticket.Config{DBPath: "   "}).Validate(); err == nil {
		t.Fatal("expected blank db_path to fail Validate")
	}
	if err := (ticket.Config{DBPath: "./data/ticket.db"}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}
