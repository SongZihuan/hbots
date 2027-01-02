package service_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	auth "github.com/SongZihuan/hbots/auth/internal/service"
	_ "modernc.org/sqlite"
)

const (
	testOAuthOrigin   = "https://as.example.com"
	testOAuthVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
)

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func newOAuthTestService(t *testing.T) (*auth.Service, string, *auth.User, *auth.User) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	svc, err := auth.New(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := svc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, dbPath, admin, alice
}

func TestValidateAndMatchOAuthRedirectURI(t *testing.T) {
	valid := []string{
		"https://example.com/callback",
		"HTTPS://Example.COM:8443/cb?state=1",
		"http://127.0.0.1/cb",
		"http://127.0.0.1:8080/cb",
		"http://localhost/cb",
		"HTTP://LOCALHOST:3000/callback",
		"http://[::1]/cb",
		"http://[::1]:9090/cb",
		"com.example.app://callback",
		"com.example.app:/callback",
		"COM.Example.App-1://oauth/cb",
		"io.example+app:/cb",
	}
	for _, uri := range valid {
		if err := auth.ValidateOAuthRedirectURI(uri); err != nil {
			t.Errorf("ValidateOAuthRedirectURI(%q) unexpected error: %v", uri, err)
		}
	}
	if err := auth.ValidateOAuthRedirectURIs(valid); err != nil {
		t.Fatalf("ValidateOAuthRedirectURIs(valid) unexpected error: %v", err)
	}

	invalid := []string{
		"", "   ", " https://example.com/cb",
		"https://example.com/cb#frag", "https://example.com/cb#", "http://127.0.0.1:8080/cb#",
		"javascript:alert(1)", "data:text/html,<script>alert(1)</script>", "file:///etc/passwd",
		"custom://callback", "com.example.app:", "com.example.app://", "com.example.app:opaque",
		"127.0.0.1://cb", "com..example://cb", "http://example.com/cb",
		"http://127.0.0.1.example.com/cb", "http://localhost.example.com/cb", "http://127.0.0.2/cb",
		"https://", "https://:8443/cb", "https://user:pass@example.com/cb", "http://user@127.0.0.1:8080/cb",
		"https://example.com/bad path", "https://example.com/\nbad",
	}
	for _, uri := range invalid {
		if err := auth.ValidateOAuthRedirectURI(uri); !errors.Is(err, auth.ErrOAuthInvalidRedirectURI) {
			t.Errorf("ValidateOAuthRedirectURI(%q) err = %v, want ErrOAuthInvalidRedirectURI", uri, err)
		}
	}
	if err := auth.ValidateOAuthRedirectURIs(nil); !errors.Is(err, auth.ErrOAuthInvalidRedirectURI) {
		t.Fatalf("ValidateOAuthRedirectURIs(nil) err = %v", err)
	}
	if err := auth.ValidateOAuthRedirectURIs([]string{}); !errors.Is(err, auth.ErrOAuthInvalidRedirectURI) {
		t.Fatalf("ValidateOAuthRedirectURIs(empty) err = %v", err)
	}

	// Dynamic loopback port matching.
	if !auth.MatchOAuthRedirectURI([]string{"http://127.0.0.1:8080/cb"}, "http://127.0.0.1:54321/cb") {
		t.Fatal("expected ipv4 loopback dynamic port match")
	}
	if !auth.MatchOAuthRedirectURI([]string{"http://localhost/cb?k=v"}, "http://localhost:43210/cb?k=v") {
		t.Fatal("expected localhost dynamic port match")
	}
	if !auth.MatchOAuthRedirectURI([]string{"http://[::1]:8080/cb"}, "http://[::1]:43210/cb") {
		t.Fatal("expected ipv6 loopback dynamic port match")
	}
	for _, tc := range [][2]string{
		{"https://client.example.com:8443/cb", "https://client.example.com:9443/cb"},
		{"https://127.0.0.1:8443/cb", "https://127.0.0.1:9443/cb"},
		{"http://127.0.0.1:8080/cb", "http://127.0.0.1:9090/other"},
		{"http://127.0.0.1:8080/cb?a=1", "http://127.0.0.1:9090/cb?a=2"},
		{"http://127.0.0.1:8080/cb", "http://localhost:8080/cb"},
		{"http://127.0.0.1:8080/cb", "http://[::1]:8080/cb"},
		{"http://127.0.0.1:8080/cb", "http://127.0.0.1:99999/cb"},
		{"http://127.0.0.1:8080/cb", "http://127.0.0.1:/cb"},
	} {
		if auth.MatchOAuthRedirectURI([]string{tc[0]}, tc[1]) {
			t.Errorf("MatchOAuthRedirectURI(%q, %q) = true, want false", tc[0], tc[1])
		}
	}
}

func TestOAuthClientRegisterPersistenceAndValidation(t *testing.T) {
	svc, dbPath, admin, _ := newOAuthTestService(t)

	c1, err := svc.RegisterOAuthClient(auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c1.ClientID, "hbots_") || c1.TokenEndpointAuthMethod != "none" || c1.ClientIDIssuedAt <= 0 {
		t.Fatalf("unexpected c1: %+v", c1)
	}
	if !reflect.DeepEqual(c1.GrantTypes, []string{"authorization_code"}) || !reflect.DeepEqual(c1.ResponseTypes, []string{"code"}) {
		t.Fatalf("unexpected c1 defaults: %+v", c1)
	}

	c2, err := svc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:              "  Demo Client  ",
		RedirectURIs:            []string{"http://127.0.0.1:4321/cb", "com.example.app:/cb"},
		GrantTypes:              []string{"authorization_code", "refresh_token", "authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c2.ClientName != "Demo Client" || !reflect.DeepEqual(c2.GrantTypes, []string{"authorization_code", "refresh_token"}) {
		t.Fatalf("unexpected c2: %+v", c2)
	}

	// Mutating users/tokens via saveState must preserve oauth_clients.
	if _, _, err := svc.IssueToken(admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := auth.New(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	if got, err := reopened.GetOAuthClient(c1.ClientID); err != nil || !reflect.DeepEqual(got, c1) {
		t.Fatalf("GetOAuthClient(c1) = %+v, err=%v", got, err)
	}
	if got, err := reopened.GetOAuthClient(c2.ClientID); err != nil || !reflect.DeepEqual(got, c2) {
		t.Fatalf("GetOAuthClient(c2) = %+v, err=%v", got, err)
	}
	if _, err := reopened.GetOAuthClient("missing"); !errors.Is(err, auth.ErrOAuthClientNotFound) {
		t.Fatalf("GetOAuthClient(missing) err = %v, want ErrOAuthClientNotFound", err)
	}

	// Validation errors.
	badCases := []struct {
		req  auth.OAuthClient
		want error
	}{
		{auth.OAuthClient{}, auth.ErrOAuthInvalidRedirectURI},
		{auth.OAuthClient{RedirectURIs: []string{"http://example.com/cb"}}, auth.ErrOAuthInvalidRedirectURI},
		{auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}, TokenEndpointAuthMethod: "client_secret_basic"}, auth.ErrOAuthInvalidClientMetadata},
		{auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}, GrantTypes: []string{"client_credentials"}}, auth.ErrOAuthInvalidClientMetadata},
		{auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}, GrantTypes: []string{"refresh_token"}}, auth.ErrOAuthInvalidClientMetadata},
		{auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}, ResponseTypes: []string{"token"}}, auth.ErrOAuthInvalidClientMetadata},
		{auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}, ClientName: strings.Repeat("a", 257)}, auth.ErrOAuthInvalidClientMetadata},
	}
	for _, tc := range badCases {
		if _, err := reopened.RegisterOAuthClient(tc.req); !errors.Is(err, tc.want) {
			t.Errorf("RegisterOAuthClient(%+v) err = %v, want %v", tc.req, err, tc.want)
		}
	}
}

func TestOAuthClientRegisterEviction(t *testing.T) {
	evictSvc, evictDBPath, _, _ := newOAuthTestService(t)
	seedDB, err := sql.Open("sqlite", evictDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = seedDB.Close() }()

	const maxRegisteredOAuthClients = 1024
	tx, err := seedDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO oauth_clients (client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	_, _ = stmt.Exec("seed_tie_b", "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 10)
	_, _ = stmt.Exec("seed_tie_a", "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 10)
	for i := range maxRegisteredOAuthClients - 3 {
		if _, err := stmt.Exec(fmt.Sprintf("seed_%04d", i), "seed", `["https://example.com/cb"]`, `["authorization_code"]`, `["code"]`, "none", 20+i); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if _, err := evictSvc.RegisterOAuthClient(auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := evictSvc.GetOAuthClient("seed_tie_a"); err != nil {
		t.Fatalf("seed_tie_a should remain at cap 1024: %v", err)
	}
	if _, err := evictSvc.RegisterOAuthClient(auth.OAuthClient{RedirectURIs: []string{"https://example.com/cb"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := evictSvc.GetOAuthClient("seed_tie_a"); !errors.Is(err, auth.ErrOAuthClientNotFound) {
		t.Fatalf("seed_tie_a should be evicted at 1025: %v", err)
	}
	if _, err := evictSvc.GetOAuthClient("seed_tie_b"); err != nil {
		t.Fatalf("seed_tie_b should remain after 1025: %v", err)
	}
}

func TestOAuthGrantIssueConsumeAndReverify(t *testing.T) {
	svc, dbPath, admin, alice := newOAuthTestService(t)
	frozen, err := svc.CreateUser("bob", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FreezeUser(frozen.ID); err != nil {
		t.Fatal(err)
	}
	dup1, err := svc.CreateUser("dup", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser("dup", []string{"user"}); err != nil {
		t.Fatal(err)
	}
	charlie, err := svc.CreateUser("charlie", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}

	// Rejections.
	if _, err := svc.IssueOAuthGrant("   "); !errors.Is(err, auth.ErrOAuthUserRequired) {
		t.Fatalf("blank err = %v", err)
	}
	if _, err := svc.IssueOAuthGrant("missing"); !errors.Is(err, auth.ErrOAuthUserNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	if _, err := svc.IssueOAuthGrant("dup"); !errors.Is(err, auth.ErrOAuthUserAmbiguous) {
		t.Fatalf("ambiguous err = %v", err)
	}
	if _, err := svc.IssueOAuthGrant("bob"); !errors.Is(err, auth.ErrOAuthUserUnavailable) {
		t.Fatalf("frozen name err = %v", err)
	}
	if _, err := svc.IssueOAuthGrant(frozen.ID); !errors.Is(err, auth.ErrOAuthUserUnavailable) {
		t.Fatalf("frozen id err = %v", err)
	}

	// Admin users can receive and consume one-time grant codes by name or ID.
	gAdminByName, err := svc.IssueOAuthGrant("admin")
	if err != nil || len(gAdminByName.Code) != 64 || gAdminByName.UserID != admin.ID || gAdminByName.Username != "admin" {
		t.Fatalf("IssueOAuthGrant(admin) = %+v, err=%v", gAdminByName, err)
	}
	gotAdmin, err := svc.ConsumeOAuthGrant(gAdminByName.Code)
	if err != nil || gotAdmin.ID != admin.ID || !slices.Contains(gotAdmin.Roles, auth.RoleAdmin) {
		t.Fatalf("ConsumeOAuthGrant(admin name) = %+v, err=%v", gotAdmin, err)
	}
	gAdminByID, err := svc.IssueOAuthGrant(admin.ID)
	if err != nil || len(gAdminByID.Code) != 64 || gAdminByID.UserID != admin.ID || gAdminByID.Username != "admin" {
		t.Fatalf("IssueOAuthGrant(admin.ID) = %+v, err=%v", gAdminByID, err)
	}
	gotAdminByID, err := svc.ConsumeOAuthGrant(gAdminByID.Code)
	if err != nil || gotAdminByID.ID != admin.ID || !slices.Contains(gotAdminByID.Roles, auth.RoleAdmin) {
		t.Fatalf("ConsumeOAuthGrant(admin id) = %+v, err=%v", gotAdminByID, err)
	}

	// Valid issue by name and by ID.
	g1, err := svc.IssueOAuthGrant("alice")
	if err != nil || len(g1.Code) != 64 || g1.UserID != alice.ID || g1.Username != "alice" || g1.ExpiresAt.IsZero() {
		t.Fatalf("IssueOAuthGrant(alice) = %+v, err=%v", g1, err)
	}

	g2, err := svc.IssueOAuthGrant(dup1.ID)
	if err != nil || g2.UserID != dup1.ID {
		t.Fatalf("IssueOAuthGrant(dup1.ID) = %+v, err=%v", g2, err)
	}

	// Invalid code fails without deleting valid entries.
	if _, err := svc.ConsumeOAuthGrant("deadbeef"); !errors.Is(err, auth.ErrOAuthInvalidGrantCode) {
		t.Fatalf("bad code err = %v", err)
	}
	u1, err := svc.ConsumeOAuthGrant(g1.Code)
	if err != nil || u1.ID != alice.ID {
		t.Fatalf("ConsumeOAuthGrant(g1) = %+v, err=%v", u1, err)
	}
	if _, err := svc.ConsumeOAuthGrant(g1.Code); !errors.Is(err, auth.ErrOAuthInvalidGrantCode) {
		t.Fatalf("replayed grant err = %v", err)
	}
	if _, err := svc.ConsumeOAuthGrant(g2.Code); err != nil {
		t.Fatalf("ConsumeOAuthGrant(g2): %v", err)
	}

	// Re-verification on consume: freeze, promote to admin, delete user.
	gFreeze, _ := svc.IssueOAuthGrant(alice.ID)
	_, _ = svc.FreezeUser(alice.ID)
	if _, err := svc.ConsumeOAuthGrant(gFreeze.Code); !errors.Is(err, auth.ErrOAuthInvalidGrantCode) {
		t.Fatalf("frozen consume err = %v", err)
	}
	_, _ = svc.UnfreezeUser(alice.ID)
	if _, err := svc.ConsumeOAuthGrant(gFreeze.Code); !errors.Is(err, auth.ErrOAuthInvalidGrantCode) {
		t.Fatalf("frozen code must be deleted even after unfreeze, err = %v", err)
	}

	gAdmin, _ := svc.IssueOAuthGrant(alice.ID)
	_, _ = svc.SetRoles(alice.ID, []string{"bot", "admin"})
	uAdmin, err := svc.ConsumeOAuthGrant(gAdmin.Code)
	if err != nil || uAdmin.ID != alice.ID || !slices.Contains(uAdmin.Roles, auth.RoleAdmin) {
		t.Fatalf("promoted admin consume = %+v, err = %v", uAdmin, err)
	}
	_, _ = svc.SetRoles(alice.ID, []string{"bot"})

	gDel, _ := svc.IssueOAuthGrant(charlie.ID)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, _ = db.Exec(`DELETE FROM user_roles WHERE user_id = ?`, charlie.ID)
	_, _ = db.Exec(`DELETE FROM users WHERE id = ?`, charlie.ID)
	if _, err := svc.ConsumeOAuthGrant(gDel.Code); !errors.Is(err, auth.ErrOAuthInvalidGrantCode) {
		t.Fatalf("deleted user consume err = %v", err)
	}
}

func TestOAuthAuthCodeExchangeRefreshReplaySessionsAndRevoke(t *testing.T) {
	svc, dbPath, admin, alice := newOAuthTestService(t)

	issue := func(userID, resource string) string {
		t.Helper()
		c, err := svc.IssueOAuthAuthCode(auth.OAuthAuthCode{
			ClientID:            "client_1",
			UserID:              userID,
			RedirectURI:         "https://client.example.com/cb",
			CodeChallenge:       pkceS256(testOAuthVerifier),
			CodeChallengeMethod: "S256",
			Resource:            resource,
			Scope:               "mcp",
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	exchange := func(code, verifier, resource string) (auth.OAuthTokenResponse, error) {
		return svc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
			Code:              code,
			ClientID:          "client_1",
			RedirectURI:       "https://client.example.com/cb",
			CodeVerifier:      verifier,
			RequestedResource: resource,
			ExpectedResource:  testOAuthOrigin + "/mcp",
		})
	}

	// Frozen user cannot receive auth code.
	frozen, err := svc.CreateUser("frozen-user", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FreezeUser(frozen.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            "client_1",
		UserID:              frozen.ID,
		RedirectURI:         "https://client.example.com/cb",
		CodeChallenge:       pkceS256(testOAuthVerifier),
		CodeChallengeMethod: "S256",
		Resource:            testOAuthOrigin + "/mcp",
		Scope:               "mcp",
	}); !errors.Is(err, auth.ErrOAuthInvalidGrant) {
		t.Fatalf("frozen user auth code err = %v, want ErrOAuthInvalidGrant", err)
	}

	// Wrong PKCE does not consume the auth code.
	pkceCode := issue(alice.ID, testOAuthOrigin+"/mcp")
	if _, err := exchange(pkceCode, strings.Repeat("x", 43), testOAuthOrigin+"/mcp"); !errors.Is(err, auth.ErrOAuthInvalidGrant) {
		t.Fatalf("wrong PKCE err = %v, want ErrOAuthInvalidGrant", err)
	}

	// Resource mismatch returns ErrOAuthInvalidTarget without consuming.
	if _, err := exchange(pkceCode, testOAuthVerifier, "https://other.example.com/mcp"); !errors.Is(err, auth.ErrOAuthInvalidTarget) {
		t.Fatalf("resource mismatch err = %v, want ErrOAuthInvalidTarget", err)
	}

	// Valid exchange issues tokens; static VerifyToken must never accept OAuth access token.
	tokA1, err := exchange(pkceCode, testOAuthVerifier, testOAuthOrigin+"/mcp")
	if err != nil {
		t.Fatalf("exchange pkceCode: %v", err)
	}
	if _, err := svc.VerifyToken(tokA1.AccessToken); err == nil {
		t.Fatal("VerifyToken must reject OAuth access token")
	}
	// VerifyOAuthAccessToken accepts valid token and enforces publicURL.
	u, err := svc.VerifyOAuthAccessToken(tokA1.AccessToken, testOAuthOrigin)
	if err != nil || u.ID != alice.ID {
		t.Fatalf("VerifyOAuthAccessToken = %+v, err=%v", u, err)
	}
	if _, err := svc.VerifyOAuthAccessToken(tokA1.AccessToken, "https://other.example.com"); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatalf("mismatched publicURL err = %v", err)
	}

	// Rotate refresh token within same family.
	tokA2, err := svc.RotateOAuthRefreshToken(auth.OAuthRefreshRequest{
		RefreshToken:     tokA1.RefreshToken,
		ClientID:         "client_1",
		HasClientID:      true,
		ExpectedResource: testOAuthOrigin + "/mcp",
		PublicURL:        testOAuthOrigin,
	})
	if err != nil {
		t.Fatalf("RotateOAuthRefreshToken: %v", err)
	}

	// Issue unrelated session B.
	codeB := issue(alice.ID, testOAuthOrigin+"/mcp")
	tokB, err := exchange(codeB, testOAuthVerifier, testOAuthOrigin+"/mcp")
	if err != nil {
		t.Fatalf("exchange codeB: %v", err)
	}

	// ListOAuthSessions returns both active sessions.
	sessions, err := svc.ListOAuthSessions(alice.ID)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("ListOAuthSessions = %+v, err=%v (want 2)", sessions, err)
	}

	// Replay auth code A revokes entire family A, leaving family B intact.
	if _, err := exchange(pkceCode, testOAuthVerifier, testOAuthOrigin+"/mcp"); !errors.Is(err, auth.ErrOAuthInvalidAuthCode) {
		t.Fatalf("replay auth code err = %v, want ErrOAuthInvalidAuthCode", err)
	}
	if _, err := svc.VerifyOAuthAccessToken(tokA1.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("tokA1 should be revoked after code replay")
	}
	if _, err := svc.VerifyOAuthAccessToken(tokA2.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("tokA2 should be revoked after code replay")
	}
	if _, err := svc.VerifyOAuthAccessToken(tokB.AccessToken, testOAuthOrigin); err != nil {
		t.Fatalf("tokB should remain valid: %v", err)
	}
	sessions, err = svc.ListOAuthSessions(alice.ID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListOAuthSessions after replay = %+v, err=%v (want 1)", sessions, err)
	}

	// Cross-user RevokeOAuthSession fails with not found; matching user revokes cleanly.
	if err := svc.RevokeOAuthSession(admin.ID, sessions[0].FamilyID); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("cross-user revoke err = %v, want not found", err)
	}
	if err := svc.RevokeOAuthSession(alice.ID, sessions[0].FamilyID); err != nil {
		t.Fatalf("RevokeOAuthSession: %v", err)
	}
	if _, err := svc.VerifyOAuthAccessToken(tokB.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("tokB should be revoked after RevokeOAuthSession")
	}
	sessions, err = svc.ListOAuthSessions(alice.ID)
	if err != nil || len(sessions) != 0 {
		t.Fatalf("ListOAuthSessions after revoke = %+v, err=%v (want 0)", sessions, err)
	}

	// RevokeOAuthToken: unknown is no-op; access-only leaves RT usable; refresh revokes family.
	if err := svc.RevokeOAuthToken("unknown", ""); err != nil {
		t.Fatalf("revoke unknown: %v", err)
	}
	codeC := issue(alice.ID, testOAuthOrigin+"/mcp")
	tokC, err := exchange(codeC, testOAuthVerifier, testOAuthOrigin+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeOAuthToken(tokC.AccessToken, "refresh_token"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyOAuthAccessToken(tokC.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("tokC AT should be revoked")
	}
	tokC2, err := svc.RotateOAuthRefreshToken(auth.OAuthRefreshRequest{
		RefreshToken:     tokC.RefreshToken,
		ExpectedResource: testOAuthOrigin + "/mcp",
		PublicURL:        testOAuthOrigin,
	})
	if err != nil {
		t.Fatalf("refresh after AT-only revoke failed: %v", err)
	}
	if err := svc.RevokeOAuthToken(tokC2.RefreshToken, "access_token"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyOAuthAccessToken(tokC2.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("tokC2 AT should be revoked with RT")
	}

	// Cross-connection concurrent replay: exactly one exchange succeeds, the other
	// reports invalid auth code, and the issued token family is revoked.
	svc2, err := auth.New(auth.Config{DBPath: dbPath, SignKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc2.Close() })

	codeRace := issue(alice.ID, testOAuthOrigin+"/mcp")
	type exchangeResult struct {
		tok auth.OAuthTokenResponse
		err error
	}
	start := make(chan struct{})
	results := make(chan exchangeResult, 2)
	go func() {
		<-start
		tok, err := exchange(codeRace, testOAuthVerifier, testOAuthOrigin+"/mcp")
		results <- exchangeResult{tok: tok, err: err}
	}()
	go func() {
		<-start
		tok, err := svc2.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
			Code:             codeRace,
			ClientID:         "client_1",
			RedirectURI:      "https://client.example.com/cb",
			CodeVerifier:     testOAuthVerifier,
			ExpectedResource: testOAuthOrigin + "/mcp",
		})
		results <- exchangeResult{tok: tok, err: err}
	}()
	close(start)
	r1, r2 := <-results, <-results

	var success *auth.OAuthTokenResponse
	failures := 0
	for _, res := range []exchangeResult{r1, r2} {
		switch {
		case res.err == nil:
			if success != nil {
				t.Fatal("both concurrent replay exchanges succeeded")
			}
			tok := res.tok
			success = &tok
		case errors.Is(res.err, auth.ErrOAuthInvalidAuthCode):
			failures++
		default:
			t.Fatalf("unexpected concurrent replay err: %v", res.err)
		}
	}
	if success == nil || failures != 1 {
		t.Fatalf("concurrent replay: success=%v failures=%d, want 1 each", success != nil, failures)
	}
	if _, err := svc.VerifyOAuthAccessToken(success.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("tokRace should be revoked after cross-connection replay")
	}

	// Concurrent refresh attempts on same service allow exactly 1 success and revoke family.
	codeConcRT := issue(alice.ID, testOAuthOrigin+"/mcp")
	tokConcRT, err := exchange(codeConcRT, testOAuthVerifier, testOAuthOrigin+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var okCount atomic.Int64
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, rErr := svc.RotateOAuthRefreshToken(auth.OAuthRefreshRequest{
				RefreshToken:     tokConcRT.RefreshToken,
				ExpectedResource: testOAuthOrigin + "/mcp",
				PublicURL:        testOAuthOrigin,
			}); rErr == nil {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("concurrent refresh successes = %d, want 1", okCount.Load())
	}

	// Freeze invalidates active access token; promoting to admin preserves access token while VerifyToken still rejects it.
	codeStatus := issue(alice.ID, testOAuthOrigin+"/mcp")
	tokStatus, err := exchange(codeStatus, testOAuthVerifier, testOAuthOrigin+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.FreezeUser(alice.ID)
	if _, err := svc.VerifyOAuthAccessToken(tokStatus.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("frozen user token must fail VerifyOAuthAccessToken")
	}
	_, _ = svc.UnfreezeUser(alice.ID)
	_, _ = svc.SetRoles(alice.ID, []string{"admin"})
	promotedUser, err := svc.VerifyOAuthAccessToken(tokStatus.AccessToken, testOAuthOrigin)
	if err != nil || promotedUser.ID != alice.ID || !slices.Contains(promotedUser.Roles, auth.RoleAdmin) {
		t.Fatalf("promoted admin token VerifyOAuthAccessToken = %+v, err=%v", promotedUser, err)
	}
	if _, err := svc.VerifyToken(tokStatus.AccessToken); err == nil {
		t.Fatal("VerifyToken must reject promoted admin OAuth access token")
	}
	// Freezing a user who has the admin role (while another active admin exists) invalidates their OAuth access token.
	if _, err := svc.FreezeUser(alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyOAuthAccessToken(tokStatus.AccessToken, testOAuthOrigin); !errors.Is(err, auth.ErrOAuthInvalidToken) {
		t.Fatal("frozen admin user token must fail VerifyOAuthAccessToken")
	}

	// Full admin OAuth lifecycle: issue -> exchange -> verify -> refresh -> verify; VerifyToken always rejects.
	adminCode := issue(admin.ID, testOAuthOrigin+"/mcp")
	adminTok1, err := exchange(adminCode, testOAuthVerifier, testOAuthOrigin+"/mcp")
	if err != nil {
		t.Fatalf("exchange adminCode: %v", err)
	}
	if u, err := svc.VerifyOAuthAccessToken(adminTok1.AccessToken, testOAuthOrigin); err != nil || u.ID != admin.ID || !slices.Contains(u.Roles, auth.RoleAdmin) {
		t.Fatalf("VerifyOAuthAccessToken(adminTok1) = %+v, err=%v", u, err)
	}
	if _, err := svc.VerifyToken(adminTok1.AccessToken); err == nil {
		t.Fatal("VerifyToken must reject admin OAuth access token")
	}
	adminTok2, err := svc.RotateOAuthRefreshToken(auth.OAuthRefreshRequest{
		RefreshToken:     adminTok1.RefreshToken,
		ClientID:         "client_1",
		HasClientID:      true,
		ExpectedResource: testOAuthOrigin + "/mcp",
		PublicURL:        testOAuthOrigin,
	})
	if err != nil {
		t.Fatalf("RotateOAuthRefreshToken(admin): %v", err)
	}
	if u, err := svc.VerifyOAuthAccessToken(adminTok2.AccessToken, testOAuthOrigin); err != nil || u.ID != admin.ID || !slices.Contains(u.Roles, auth.RoleAdmin) {
		t.Fatalf("VerifyOAuthAccessToken(adminTok2) = %+v, err=%v", u, err)
	}
	if _, err := svc.VerifyToken(adminTok2.AccessToken); err == nil {
		t.Fatal("VerifyToken must reject rotated admin OAuth access token")
	}
}
