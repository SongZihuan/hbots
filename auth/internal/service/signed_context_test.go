package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSignedContextRoundTripAndNoTTL(t *testing.T) {
	t.Parallel()

	key := []byte("0123456789abcdef0123456789abcdef")
	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: key})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	user, err := svc.InitFirstAdmin("alice")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(user.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	tok, err := svc.IssueSignedContext(user)
	if err != nil {
		t.Fatalf("IssueSignedContext: %v", err)
	}
	if !strings.HasPrefix(tok, SignedContextPrefix) || !IsSignedContext(tok) {
		t.Fatalf("unexpected prefix: %q", tok)
	}
	if strings.Contains(tok, plain) {
		t.Fatal("signed context must not contain plaintext token")
	}

	// Verify payload contains only id, name, status, roles — no expiry/TTL fields.
	payloadB64, _, ok := strings.Cut(strings.TrimPrefix(tok, SignedContextPrefix), ".")
	if !ok {
		t.Fatalf("missing signature separator in %q", tok)
	}
	rawPayload, err := base64.RawURLEncoding.Strict().DecodeString(payloadB64)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(rawPayload, &fields); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	for _, banned := range []string{"token", "exp", "iat", "nbf", "ttl", "expires_at", "issued_at"} {
		if _, exists := fields[banned]; exists {
			t.Fatalf("signed context payload must not contain %q: %v", banned, fields)
		}
	}
	if len(fields) != 4 {
		t.Fatalf("unexpected payload fields: %v", fields)
	}

	got, err := svc.VerifySignedContext(tok)
	if err != nil {
		t.Fatalf("VerifySignedContext: %v", err)
	}
	if got.ID != user.ID || got.Name != user.Name || got.Status != StatusActive || !slices.Equal(got.Roles, user.Roles) {
		t.Fatalf("VerifySignedContext = %+v, want user %+v", got, user)
	}

	// VerifyToken must strictly reject hbsc1: (preserves /v1/ops/* static-only semantics).
	if _, err := svc.VerifyToken(tok); err == nil {
		t.Fatal("VerifyToken must reject hbsc1: signed context")
	}

	// Deterministic pre-signed token without any timestamp verifies unconditionally.
	staticPayload := `{"id":"u-old","name":"legacy","status":"active","roles":["admin"]}`
	b64 := base64.RawURLEncoding.EncodeToString([]byte(staticPayload))
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(SignedContextPrefix + b64))
	preSigned := SignedContextPrefix + b64 + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	legacyUser, err := svc.VerifySignedContext(preSigned)
	if err != nil || legacyUser.ID != "u-old" || !slices.Contains(legacyUser.Roles, RoleAdmin) {
		t.Fatalf("VerifySignedContext(preSigned) = %+v, err=%v", legacyUser, err)
	}
}

func TestSignedContextRejectsTamperingAndMalformed(t *testing.T) {
	t.Parallel()

	key := []byte("0123456789abcdef0123456789abcdef")
	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: key})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	otherKey := []byte("fedcba9876543210fedcba9876543210")
	otherSvc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "other.db"), SignKey: otherKey})
	if err != nil {
		t.Fatalf("New other: %v", err)
	}
	t.Cleanup(func() { _ = otherSvc.Close() })

	user := &User{ID: "u1", Name: "bot", Status: StatusActive, Roles: []string{"bot"}}
	valid, err := svc.IssueSignedContext(user)
	if err != nil {
		t.Fatalf("IssueSignedContext: %v", err)
	}
	_, sigB64, _ := strings.Cut(strings.TrimPrefix(valid, SignedContextPrefix), ".")
	escalated := base64.RawURLEncoding.EncodeToString([]byte(`{"id":"u1","name":"bot","status":"active","roles":["admin"]}`))

	wrongKeyTok, err := otherSvc.IssueSignedContext(user)
	if err != nil {
		t.Fatalf("other IssueSignedContext: %v", err)
	}
	frozenPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"id":"u1","name":"bot","status":"frozen","roles":["bot"]}`))
	frozenSig := base64.RawURLEncoding.EncodeToString(svc.hmacSum(SignedContextPrefix + frozenPayload))

	for _, bad := range []string{
		"",
		"not-signed",
		" " + valid,
		strings.TrimPrefix(valid, SignedContextPrefix),
		SignedContextPrefix + escalated + "." + sigB64,
		valid + "x",
		valid + ".extra",
		SignedContextPrefix + ".",
		wrongKeyTok,
		SignedContextPrefix + frozenPayload + "." + frozenSig,
	} {
		if _, err := svc.VerifySignedContext(bad); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("VerifySignedContext(%q) err = %v, want ErrUnauthorized", bad, err)
		}
	}
}

func TestSignedContextFailClosedWithoutSignKey(t *testing.T) {
	t.Parallel()

	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	user, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(user.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if _, err := svc.IssueSignedContext(user); err == nil {
		t.Fatal("IssueSignedContext must fail closed without signKey")
	}
	if _, err := svc.VerifySignedContext(SignedContextPrefix + "abc.def"); err == nil {
		t.Fatal("VerifySignedContext must fail closed without signKey")
	}
	if _, err := svc.ExchangeExternalToken(plain, "https://example.com"); err == nil {
		t.Fatal("ExchangeExternalToken must fail closed without signKey")
	}
}

func TestExchangeExternalTokenStaticOAuthAndRejectsSignedContext(t *testing.T) {
	t.Parallel()

	const publicURL = "https://hbots.example.com"
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	svc, err := New(Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("0123456789abcdef0123456789abcdef")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	admin, err := svc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	staticTok, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	client, err := svc.RegisterOAuthClient(OAuthClient{ClientName: "cli", RedirectURIs: []string{"https://client.example.com/cb"}})
	if err != nil {
		t.Fatalf("RegisterOAuthClient: %v", err)
	}
	code, err := svc.IssueOAuthAuthCode(OAuthAuthCode{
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
	oauthTok, err := svc.ExchangeOAuthAuthCode(OAuthCodeExchangeRequest{
		Code:             code,
		ClientID:         client.ClientID,
		RedirectURI:      "https://client.example.com/cb",
		CodeVerifier:     verifier,
		ExpectedResource: publicURL + "/mcp",
	})
	if err != nil {
		t.Fatalf("ExchangeOAuthAuthCode: %v", err)
	}

	// Static token exchanges into hbsc1: without plaintext.
	sc1, err := svc.ExchangeExternalToken(staticTok, publicURL)
	if err != nil || !IsSignedContext(sc1) || strings.Contains(sc1, staticTok) {
		t.Fatalf("ExchangeExternalToken(static) = %q, err=%v", sc1, err)
	}
	// OAuth token exchanges into hbsc1: when publicURL matches, rejects when mismatched.
	sc2, err := svc.ExchangeExternalToken(oauthTok.AccessToken, publicURL)
	if err != nil || !IsSignedContext(sc2) || strings.Contains(sc2, oauthTok.AccessToken) {
		t.Fatalf("ExchangeExternalToken(oauth) = %q, err=%v", sc2, err)
	}
	if _, err := svc.ExchangeExternalToken(oauthTok.AccessToken, "https://other.example.com"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong audience err = %v, want ErrUnauthorized", err)
	}
	// Rejects hbsc1: as external credential (even with whitespace).
	for _, bad := range []string{sc1, " " + sc1, "", "unknown"} {
		if _, err := svc.ExchangeExternalToken(bad, publicURL); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("ExchangeExternalToken(%q) err = %v, want ErrUnauthorized", bad, err)
		}
	}
}
