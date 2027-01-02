package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	opsapp "github.com/SongZihuan/hbots/hbots/internal/ops/app"
	opsconfig "github.com/SongZihuan/hbots/hbots/internal/ops/config"
)

func TestConnectRequiresTokenWhenRequested(t *testing.T) {
	t.Setenv(opsconfig.EnvConfigPath, "")
	t.Setenv(opsconfig.EnvOpsURL, "")
	t.Setenv(opsconfig.EnvOpsToken, "")
	cfgPath := filepath.Join(t.TempDir(), "ops.yaml")
	if _, _, _, err := opsapp.Connect(opsapp.Options{ConfigPath: cfgPath}, true); err == nil {
		t.Fatal("expected error when ops token is missing")
	}
}

func TestPairPersistsToOpsConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ops/pair" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(commonopsapi.PairRedeemResponse{
			User:    commonopsapi.User{ID: "u1", Name: "admin", Status: "active", Roles: []string{"admin"}},
			Token:   "tok-admin-1",
			TokenID: "t1",
		})
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), ".hbots", "ops.yaml")
	out, err := opsapp.Pair(context.Background(), opsapp.Options{
		ConfigPath: cfgPath,
		OpsURL:     srv.URL,
	}, "code-123", "admin")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if out.ConfigPath != cfgPath || out.Result.Token != "tok-admin-1" {
		t.Fatalf("unexpected PairOutcome: %+v", out)
	}
	cfg, err := opsconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpsURL != srv.URL || cfg.OpsToken != "tok-admin-1" {
		t.Fatalf("persisted ops config = %+v", cfg)
	}
}

func TestResolvePushTargets(t *testing.T) {
	targets, err := opsapp.ResolvePushTargets("", "", []string{"./a.star", "./b.star"})
	if err != nil || len(targets) != 2 || targets[0].Name != "a" || targets[1].Name != "b" {
		t.Fatalf("batch targets = %+v err=%v", targets, err)
	}
	if _, err := opsapp.ResolvePushTargets("x", "", []string{"./a.star", "./b.star"}); err == nil {
		t.Fatal("expected error for --name with batch push")
	}
}

func TestConfigHelpersAndClientInterface(t *testing.T) {
	t.Setenv(opsconfig.EnvConfigPath, "")
	t.Setenv(opsconfig.EnvOpsURL, "")
	t.Setenv(opsconfig.EnvOpsToken, "")

	explicit := filepath.Join(t.TempDir(), "custom-ops.yaml")
	if got, err := opsapp.ResolveConfigPath(explicit); err != nil || got != explicit {
		t.Fatalf("ResolveConfigPath = (%q, %v), want (%q, nil)", got, err, explicit)
	}
	if err := opsapp.CheckConfig(explicit); err == nil {
		t.Fatal("expected error for missing ops config")
	}
	if got := opsapp.ResolveConfiguredURL(explicit); got != "" {
		t.Fatalf("ResolveConfiguredURL(missing) = %q, want empty", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ops/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(commonopsapi.StatusResponse{Status: "running"})
	}))
	defer srv.Close()

	if err := opsconfig.SaveOps(explicit, srv.URL+"/", "tok-ops"); err != nil {
		t.Fatal(err)
	}
	if err := opsapp.CheckConfig(explicit); err != nil {
		t.Fatalf("CheckConfig valid: %v", err)
	}
	if got := opsapp.ResolveConfiguredURL(explicit); got != srv.URL {
		t.Fatalf("ResolveConfiguredURL(file) = %q, want %q", got, srv.URL)
	}
	t.Setenv(opsconfig.EnvOpsURL, "https://env-ops.example.test/")
	if got := opsapp.ResolveConfiguredURL(explicit); got != "https://env-ops.example.test" {
		t.Fatalf("ResolveConfiguredURL(env) = %q, want https://env-ops.example.test", got)
	}

	cl, _, _, err := opsapp.Connect(opsapp.Options{ConfigPath: explicit, OpsURL: srv.URL, OpsToken: "tok-ops"}, true)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	st, err := cl.Status(context.Background())
	if err != nil || st.Status != "running" {
		t.Fatalf("cl.Status = (%+v, %v)", st, err)
	}
}
