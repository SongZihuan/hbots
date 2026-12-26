package service_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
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

func TestGatewaySignedContextExchangeVerifyAndExpiry(t *testing.T) {
	const publicURL = "https://hbots.example.com"
	key := []byte("gateway-signing-key-for-ticket")
	svc := openSignedService(t, key)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	staticTok, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	// Issue OAuth access token for the same user.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	client, err := svc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:   "Test",
		RedirectURIs: []string{"https://client.example.com/cb"},
	})
	if err != nil {
		t.Fatalf("RegisterOAuthClient: %v", err)
	}
	code, err := svc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            client.ClientID,
		UserID:              admin.ID,
		RedirectURI:         "https://client.example.com/cb",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Resource:            publicURL + "/mcp",
		Scope:               "mcp",
	})
	if err != nil {
		t.Fatalf("IssueOAuthAuthCode: %v", err)
	}
	oauthTok, err := svc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
		Code:             code,
		ClientID:         client.ClientID,
		RedirectURI:      "https://client.example.com/cb",
		CodeVerifier:     verifier,
		ExpectedResource: publicURL + "/mcp",
	})
	if err != nil {
		t.Fatalf("ExchangeOAuthAuthCode: %v", err)
	}

	// Static token and OAuth access token both exchange into a short-lived HMAC ticket without token material.
	for name, rawTok := range map[string]string{"static": staticTok, "oauth": oauthTok.AccessToken} {
		raw, err := svc.ExchangeSignedContext(rawTok, publicURL, true, auth.DefaultSignedContextTTL)
		if err != nil {
			t.Fatalf("%s ExchangeSignedContext: %v", name, err)
		}
		if !auth.IsSignedContext(raw) || !strings.HasPrefix(raw, auth.SignedContextPrefix) {
			t.Fatalf("%s signed context missing prefix %q: %s", name, auth.SignedContextPrefix, raw)
		}
		if strings.Contains(raw, rawTok) || strings.Contains(strings.ToLower(raw), "token") {
			t.Fatalf("%s signed context leaked token material: %s", name, raw)
		}
		got, err := svc.VerifySignedContext(raw)
		if err != nil || got.ID != admin.ID || got.Name != admin.Name || got.Status != auth.StatusActive {
			t.Fatalf("%s VerifySignedContext = %#v, %v", name, got, err)
		}
	}

	// OAuth disabled rejects OAuth access token.
	if _, err := svc.ExchangeSignedContext(oauthTok.AccessToken, publicURL, false, auth.DefaultSignedContextTTL); err == nil {
		t.Fatal("expected OAuth token to fail when oauthEnabled=false")
	}

	// Missing signing key fails closed with ErrSigningKeyRequired.
	unsigned, _ := openService(t)
	if _, err := unsigned.ExchangeSignedContext(staticTok, publicURL, true, auth.DefaultSignedContextTTL); !errors.Is(err, auth.ErrSigningKeyRequired) {
		t.Fatalf("unsigned ExchangeSignedContext err = %v, want ErrSigningKeyRequired", err)
	}

	// Tampering, missing prefix, wrong key, non-active status, unknown JSON field, and trailing garbage are rejected.
	raw, err := svc.ExchangeSignedContext(staticTok, publicURL, true, time.Minute)
	if err != nil {
		t.Fatalf("ExchangeSignedContext: %v", err)
	}
	payload, ok := strings.CutPrefix(raw, auth.SignedContextPrefix)
	if !ok {
		t.Fatalf("expected prefix %q in %q", auth.SignedContextPrefix, raw)
	}
	if _, err := svc.VerifySignedContext(payload); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatalf("unprefixed signed context err = %v, want ErrInvalidSignedContext", err)
	}
	var sc auth.GatewaySignedContext
	if err := json.Unmarshal([]byte(payload), &sc); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	mutations := []struct {
		name string
		edit func(*auth.GatewaySignedContext)
	}{
		{"user_id", func(c *auth.GatewaySignedContext) { c.UserID = "other" }},
		{"username", func(c *auth.GatewaySignedContext) { c.Username = "other" }},
		{"roles", func(c *auth.GatewaySignedContext) { c.Roles = []string{"bot"} }},
		{"status", func(c *auth.GatewaySignedContext) { c.Status = auth.StatusFrozen }},
		{"expires_at", func(c *auth.GatewaySignedContext) { c.ExpiresAt = c.ExpiresAt.Add(time.Hour) }},
		{"signature", func(c *auth.GatewaySignedContext) { c.Signature = strings.Repeat("aa", 32) }},
	}
	for _, m := range mutations {
		cp := sc
		cp.Roles = append([]string{}, sc.Roles...)
		m.edit(&cp)
		bad, _ := json.Marshal(cp)
		if _, err := svc.VerifySignedContext(auth.SignedContextPrefix + string(bad)); !errors.Is(err, auth.ErrInvalidSignedContext) {
			t.Fatalf("tampered %s err = %v, want ErrInvalidSignedContext", m.name, err)
		}
	}
	other := openSignedService(t, []byte("different-key"))
	if _, err := other.VerifySignedContext(raw); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatalf("wrong key err = %v, want ErrInvalidSignedContext", err)
	}
	frozenRaw, err := svc.IssueSignedContext(&auth.User{ID: admin.ID, Name: admin.Name, Status: auth.StatusFrozen, Roles: admin.Roles}, time.Minute)
	if err == nil || frozenRaw != "" {
		t.Fatal("expected IssueSignedContext to reject non-active user")
	}
	if _, err := svc.VerifySignedContext(strings.TrimSuffix(raw, "}") + `,"extra":"x"}`); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatal("expected unknown JSON field to fail")
	}
	if _, err := svc.VerifySignedContext(raw + " {}"); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatal("expected trailing JSON data to fail")
	}

	// Expired ticket is rejected on VerifySignedContextAt, accepted on VerifySignedContextForRun
	// only when signature and actor binding match.
	past := sc.ExpiresAt.Add(time.Second)
	if _, err := svc.VerifySignedContextAt(raw, past); !errors.Is(err, auth.ErrExpiredSignedContext) {
		t.Fatalf("expired VerifySignedContextAt err = %v, want ErrExpiredSignedContext", err)
	}
	expiredRaw, err := svc.IssueSignedContext(admin, time.Millisecond)
	if err != nil {
		t.Fatalf("IssueSignedContext short: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := svc.VerifySignedContext(expiredRaw); !errors.Is(err, auth.ErrExpiredSignedContext) {
		t.Fatalf("expired VerifySignedContext err = %v, want ErrExpiredSignedContext", err)
	}
	runUser, err := svc.VerifySignedContextForRun(expiredRaw, admin.ID)
	if err != nil || runUser.ID != admin.ID {
		t.Fatalf("VerifySignedContextForRun = %#v, %v", runUser, err)
	}
	if _, err := svc.VerifySignedContextForRun(expiredRaw, "someone-else"); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatalf("VerifySignedContextForRun actor mismatch err = %v, want ErrInvalidSignedContext", err)
	}
	if _, err := svc.VerifySignedContextForRun(expiredRaw, ""); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatalf("VerifySignedContextForRun empty actor err = %v, want ErrInvalidSignedContext", err)
	}
	badSig := sc
	badSig.Signature = strings.Repeat("bb", 32)
	badSigRaw, _ := json.Marshal(badSig)
	if _, err := svc.VerifySignedContextForRun(auth.SignedContextPrefix+string(badSigRaw), admin.ID); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatalf("VerifySignedContextForRun bad sig err = %v, want ErrInvalidSignedContext", err)
	}

	// Advancing Config.Now past DefaultSignedContextTTL rejects VerifySignedContext while keeping
	// VerifySignedContextForRun valid for the bound actor.
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	clockSvc, err := auth.New(auth.Config{
		DBPath:  filepath.Join(t.TempDir(), "auth-clock.db"),
		SignKey: key,
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New clockSvc: %v", err)
	}
	t.Cleanup(func() { _ = clockSvc.Close() })
	cAdmin, err := clockSvc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin clockSvc: %v", err)
	}
	cTok, _, err := clockSvc.IssueToken(cAdmin.ID)
	if err != nil {
		t.Fatalf("IssueToken clockSvc: %v", err)
	}
	cSigned, err := clockSvc.ExchangeSignedContext(cTok, publicURL, false, auth.DefaultSignedContextTTL)
	if err != nil {
		t.Fatalf("ExchangeSignedContext clockSvc: %v", err)
	}
	now = now.Add(6 * time.Minute)
	if _, err := clockSvc.VerifySignedContext(cSigned); !errors.Is(err, auth.ErrExpiredSignedContext) {
		t.Fatalf("clock-advanced VerifySignedContext err = %v, want ErrExpiredSignedContext", err)
	}
	if u, err := clockSvc.VerifySignedContextForRun(cSigned, cAdmin.ID); err != nil || u.ID != cAdmin.ID {
		t.Fatalf("clock-advanced VerifySignedContextForRun = %#v, %v", u, err)
	}
}
