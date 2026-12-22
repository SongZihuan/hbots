package secret_test

import (
	"testing"

	"github.com/SongZihuan/hbots/secret"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (secret.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (secret.Config{StorePath: "   "}).Validate(); err == nil {
		t.Fatal("expected blank store_path to fail Validate")
	}
	if err := (secret.Config{StorePath: "./data/secrets"}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}
