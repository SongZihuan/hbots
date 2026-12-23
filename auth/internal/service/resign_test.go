package service_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auth "github.com/SongZihuan/hbots/auth/internal/service"
)

func openSignedService(t *testing.T, key []byte) *auth.Service {
	t.Helper()
	svc, err := auth.New(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: key})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func sampleRequest() auth.RequestContext {
	return auth.RequestContext{
		Action:      "deploy.apply",
		Target:      "prod/api",
		Params:      map[string]string{"image": "api:1.2.3", "replicas": "2"},
		RequestedAt: time.Date(2026, 12, 22, 8, 0, 0, 123, time.UTC),
	}
}

func TestFingerprintStableAndSensitiveToMutation(t *testing.T) {
	req := sampleRequest()
	first, err := auth.Fingerprint(req)
	if err != nil {
		t.Fatalf("Fingerprint: %v", err)
	}
	req.Params = map[string]string{"replicas": "2", "image": "api:1.2.3"}
	req.RequestedAt = req.RequestedAt.In(time.FixedZone("CST", 8*3600))
	second, err := auth.Fingerprint(req)
	if err != nil {
		t.Fatalf("Fingerprint again: %v", err)
	}
	if first == "" || first != second {
		t.Fatalf("fingerprint not stable: %q vs %q", first, second)
	}

	mutated := []auth.RequestContext{
		{Action: "deploy.rollback", Target: req.Target, Params: req.Params, RequestedAt: req.RequestedAt},
		{Action: req.Action, Target: "staging/api", Params: req.Params, RequestedAt: req.RequestedAt},
		{Action: req.Action, Target: req.Target, Params: map[string]string{"image": "api:9.9.9", "replicas": "2"}, RequestedAt: req.RequestedAt},
		{Action: req.Action, Target: req.Target, Params: req.Params, RequestedAt: req.RequestedAt.Add(time.Nanosecond)},
	}
	for i, next := range mutated {
		got, err := auth.Fingerprint(next)
		if err != nil {
			t.Fatalf("Fingerprint mutated[%d]: %v", i, err)
		}
		if got == first {
			t.Fatalf("mutated request[%d] kept the same fingerprint", i)
		}
	}
}

func TestExchangeStripsTokenAndVerifySucceedsAfterHours(t *testing.T) {
	svc := openSignedService(t, []byte("gateway-signing-key"))
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := sampleRequest()
	signed, err := svc.Exchange(plain, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if signed.UserID != admin.ID || signed.Fingerprint == "" || signed.Signature == "" {
		t.Fatalf("unexpected signed context: %#v", signed)
	}
	encoded, err := json.Marshal(signed)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(encoded), plain) || strings.Contains(strings.ToLower(string(encoded)), "token") {
		t.Fatalf("signed context leaked token material: %s", encoded)
	}
	if err := svc.Verify(signed, req, auth.RoleAdmin); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := svc.Verify(signed, req, auth.RoleAdmin); err != nil {
		t.Fatalf("Verify after simulated approval wait: %v", err)
	}
}

func TestVerifyRejectsTamperingMissingRoleAndBadInput(t *testing.T) {
	key := []byte("gateway-signing-key")
	svc := openSignedService(t, key)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := sampleRequest()
	signed, err := svc.Exchange(plain, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	tamperedUser := signed
	tamperedUser.UserID = "other-user"
	if err := svc.Verify(tamperedUser, req); err == nil {
		t.Fatal("expected tampered UserID to fail")
	}

	tamperedRoles := signed
	tamperedRoles.Roles = []string{"ops"}
	if err := svc.Verify(tamperedRoles, req); err == nil {
		t.Fatal("expected tampered Roles to fail")
	}

	tamperedParams := req
	tamperedParams.Params = map[string]string{"image": "api:evil", "replicas": "2"}
	if err := svc.Verify(signed, tamperedParams); err == nil {
		t.Fatal("expected tampered params to fail")
	}

	tamperedTime := req
	tamperedTime.RequestedAt = req.RequestedAt.Add(time.Second)
	if err := svc.Verify(signed, tamperedTime); err == nil {
		t.Fatal("expected tampered request time to fail")
	}

	tamperedFP := signed
	tamperedFP.Fingerprint = strings.Repeat("ab", 32)
	if err := svc.Verify(tamperedFP, req); err == nil {
		t.Fatal("expected tampered fingerprint to fail")
	}

	tamperedSig := signed
	tamperedSig.Signature = strings.Repeat("cd", 32)
	if err := svc.Verify(tamperedSig, req); err == nil {
		t.Fatal("expected tampered signature to fail")
	}

	if err := svc.Verify(signed, req, "ops"); err == nil {
		t.Fatal("expected missing required role to fail")
	}

	other := openSignedService(t, []byte("another-key"))
	if err := other.Verify(signed, req); err == nil {
		t.Fatal("expected verify with a different key to fail")
	}
	same := openSignedService(t, key)
	if err := same.Verify(signed, req, auth.RoleAdmin); err != nil {
		t.Fatalf("downstream Verify with injected key: %v", err)
	}

	unsigned, _ := openService(t)
	if _, err := unsigned.Exchange(plain, req); err == nil {
		t.Fatal("expected empty signing key to fail")
	}
	var missing *auth.Service
	if _, err := missing.Exchange(plain, req); err == nil {
		t.Fatal("expected nil service to fail")
	}
	if _, err := svc.Exchange("", req); err == nil {
		t.Fatal("expected empty token to fail")
	}
	if _, err := svc.Exchange(plain, auth.RequestContext{RequestedAt: req.RequestedAt}); err == nil {
		t.Fatal("expected empty action to fail")
	}
	if _, err := svc.Exchange(plain, auth.RequestContext{Action: req.Action}); err == nil {
		t.Fatal("expected zero requested_at to fail")
	}
	if _, err := auth.Fingerprint(auth.RequestContext{Action: "x", Params: map[string]string{"": "v"}, RequestedAt: req.RequestedAt}); err == nil {
		t.Fatal("expected empty param key to fail")
	}
}

func TestExchangeRejectsFrozenUserAndRevokedToken(t *testing.T) {
	svc := openSignedService(t, []byte("gateway-signing-key"))
	if _, err := svc.InitFirstAdmin("root"); err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	bot, err := svc.CreateUser("worker", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	plain, meta, err := svc.IssueToken(bot.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := sampleRequest()
	if _, err := svc.Exchange(plain, req); err != nil {
		t.Fatalf("Exchange active user: %v", err)
	}

	if _, err := svc.FreezeUser(bot.ID); err != nil {
		t.Fatalf("FreezeUser: %v", err)
	}
	if _, err := svc.Exchange(plain, req); err == nil {
		t.Fatal("expected frozen user exchange to fail")
	}

	if _, err := svc.UnfreezeUser(bot.ID); err != nil {
		t.Fatalf("UnfreezeUser: %v", err)
	}
	if err := svc.RevokeToken(meta.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := svc.Exchange(plain, req); err == nil {
		t.Fatal("expected revoked token exchange to fail")
	}
}
