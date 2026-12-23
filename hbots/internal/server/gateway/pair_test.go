package gateway

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
)

func newTestPairManager(t *testing.T) (*PairManager, *auth.Service, string, *time.Time) {
	t.Helper()
	dir := t.TempDir()
	authSvc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(dir, "auth.db"),
		SignKey: bytes.Repeat([]byte("k"), 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })

	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	pm := NewPairManager()
	pm.now = func() time.Time { return now }
	pm.BindAuth(authSvc)
	return pm, authSvc, dir, &now
}

func assertNoFileContains(t *testing.T, dir, secret string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("pairing code leaked to disk file %s", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func TestPairBootstrapSingleUseAndDefaultRejectAfterAdminExists(t *testing.T) {
	pm, authSvc, dir, now := newTestPairManager(t)

	// Zero admins -> allowed.
	issued, err := pm.Issue(PairIssueRequest{})
	if err != nil {
		t.Fatalf("Issue bootstrap: %v", err)
	}
	if issued.Mode != "bootstrap" {
		t.Fatalf("mode = %q, want bootstrap", issued.Mode)
	}
	if len(issued.Code) != 64 {
		t.Fatalf("code len = %d, want 64 hex chars", len(issued.Code))
	}
	if _, err := hex.DecodeString(issued.Code); err != nil {
		t.Fatalf("code is not valid hex: %v", err)
	}
	if !issued.ExpiresAt.Equal(now.Add(DefaultPairTTL)) {
		t.Fatalf("expires_at = %v, want %v", issued.ExpiresAt, now.Add(DefaultPairTTL))
	}
	assertNoFileContains(t, dir, issued.Code)

	// Issue a second bootstrap code before the first is redeemed; first redemption must invalidate both.
	second, err := pm.Issue(PairIssueRequest{})
	if err != nil {
		t.Fatalf("Issue second bootstrap: %v", err)
	}
	if second.Code == issued.Code {
		t.Fatal("two generated pairing codes must not collide")
	}

	redeemed, err := pm.Redeem(PairRedeemRequest{Code: issued.Code})
	if err != nil {
		t.Fatalf("Redeem bootstrap: %v", err)
	}
	if redeemed.User.Name != "admin" || redeemed.User.Status != "active" || len(redeemed.User.Roles) != 1 || redeemed.User.Roles[0] != "admin" {
		t.Fatalf("unexpected user: %+v", redeemed.User)
	}
	if redeemed.Token == "" || redeemed.TokenID == "" {
		t.Fatalf("expected non-empty token and token_id: %+v", redeemed)
	}
	verified, err := authSvc.VerifyToken(redeemed.Token)
	if err != nil || verified.ID != redeemed.User.ID {
		t.Fatalf("VerifyToken failed: user=%+v err=%v", verified, err)
	}
	assertNoFileContains(t, dir, issued.Code)
	assertNoFileContains(t, dir, second.Code)

	// Reusing the same code must fail.
	if _, err := pm.Redeem(PairRedeemRequest{Code: issued.Code}); !errors.Is(err, ErrPairInvalidCode) {
		t.Fatalf("second redeem err = %v, want ErrPairInvalidCode", err)
	}
	// Earlier sibling bootstrap code must also be invalidated.
	if _, err := pm.Redeem(PairRedeemRequest{Code: second.Code}); !errors.Is(err, ErrPairInvalidCode) {
		t.Fatalf("sibling bootstrap code err = %v, want ErrPairInvalidCode", err)
	}

	// Default issue must be rejected once an active admin exists, with clear user-creation hint.
	_, err = pm.Issue(PairIssueRequest{})
	if !errors.Is(err, ErrPairAdminExists) {
		t.Fatalf("default issue with existing admin err = %v, want ErrPairAdminExists", err)
	}
	if !strings.Contains(err.Error(), "管理员侧的用户创建流程") {
		t.Fatalf("error missing guidance: %v", err)
	}
}

func TestPairExpiration(t *testing.T) {
	pm, _, _, now := newTestPairManager(t)

	issued, err := pm.Issue(PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// Advance clock by full 10-minute TTL -> expired.
	*now = now.Add(DefaultPairTTL)
	if _, err := pm.Redeem(PairRedeemRequest{Code: issued.Code}); !errors.Is(err, ErrPairInvalidCode) {
		t.Fatalf("expired redeem err = %v, want ErrPairInvalidCode", err)
	}

	// Issue fresh code and redeem just before expiration -> succeeds.
	issued2, err := pm.Issue(PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(DefaultPairTTL - time.Second)
	if _, err := pm.Redeem(PairRedeemRequest{Code: issued2.Code}); err != nil {
		t.Fatalf("redeem before expiry failed: %v", err)
	}
}

func TestPairRecoverAndRevokeOld(t *testing.T) {
	pm, authSvc, dir, _ := newTestPairManager(t)

	// --revoke-old without --recover must fail.
	if _, err := pm.Issue(PairIssueRequest{RevokeOld: true}); !errors.Is(err, ErrPairRevokeRequiresRecover) {
		t.Fatalf("revoke-old without recover err = %v, want ErrPairRevokeRequiresRecover", err)
	}

	admin1, err := authSvc.CreateUser("root-admin", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	oldTok1, _, err := authSvc.IssueToken(admin1.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldTok2, _, err := authSvc.IssueToken(admin1.ID)
	if err != nil {
		t.Fatal(err)
	}
	bot, err := authSvc.CreateUser("worker-bot", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	botTok, _, err := authSvc.IssueToken(bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	admin2, err := authSvc.CreateUser("frozen-admin", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.FreezeUser(admin2.ID); err != nil {
		t.Fatal(err)
	}

	// Target validation: unknown, non-admin, frozen admin.
	if _, err := pm.Issue(PairIssueRequest{Recover: "no-such-user"}); err == nil {
		t.Fatal("recover unknown user should fail")
	}
	if _, err := pm.Issue(PairIssueRequest{Recover: bot.Name}); err == nil {
		t.Fatal("recover non-admin user should fail")
	}
	if _, err := pm.Issue(PairIssueRequest{Recover: admin2.Name}); err == nil {
		t.Fatal("recover frozen admin should fail")
	}

	// Recover without --revoke-old (by name): old tokens stay valid.
	rec1, err := pm.Issue(PairIssueRequest{Recover: admin1.Name})
	if err != nil {
		t.Fatalf("Issue recover: %v", err)
	}
	if rec1.Mode != "recover" || rec1.UserID != admin1.ID || rec1.RevokeOld {
		t.Fatalf("unexpected recover response: %+v", rec1)
	}
	res1, err := pm.Redeem(PairRedeemRequest{Code: rec1.Code})
	if err != nil {
		t.Fatalf("Redeem recover: %v", err)
	}
	if res1.User.ID != admin1.ID || res1.RevokedOldTokens != 0 {
		t.Fatalf("unexpected recover redeem: %+v", res1)
	}
	if _, err := authSvc.VerifyToken(oldTok1); err != nil {
		t.Fatalf("oldTok1 should remain valid without --revoke-old: %v", err)
	}
	if _, err := authSvc.VerifyToken(res1.Token); err != nil {
		t.Fatalf("new recover token should be valid: %v", err)
	}

	// Recover WITH --revoke-old (by user ID): old tokens remain valid BEFORE redeem, revoked AFTER redeem.
	rec2, err := pm.Issue(PairIssueRequest{Recover: admin1.ID, RevokeOld: true})
	if err != nil {
		t.Fatalf("Issue recover --revoke-old: %v", err)
	}
	assertNoFileContains(t, dir, rec2.Code)
	if _, err := authSvc.VerifyToken(oldTok1); err != nil {
		t.Fatalf("oldTok1 must not be revoked before redemption: %v", err)
	}
	res2, err := pm.Redeem(PairRedeemRequest{Code: rec2.Code})
	if err != nil {
		t.Fatalf("Redeem recover --revoke-old: %v", err)
	}
	if res2.User.ID != admin1.ID || res2.RevokedOldTokens != 3 {
		t.Fatalf("expected 3 old tokens revoked, got %+v", res2)
	}
	for i, tok := range []string{oldTok1, oldTok2, res1.Token} {
		if _, err := authSvc.VerifyToken(tok); err == nil {
			t.Fatalf("old token #%d should have been revoked", i)
		}
	}
	if _, err := authSvc.VerifyToken(res2.Token); err != nil {
		t.Fatalf("newly issued token should be valid: %v", err)
	}
	if _, err := authSvc.VerifyToken(botTok); err != nil {
		t.Fatalf("unrelated user token must not be revoked: %v", err)
	}
	assertNoFileContains(t, dir, rec2.Code)
}

func TestPairHTTPHandlersAndNonLeakingErrors(t *testing.T) {
	pm, _, _, now := newTestPairManager(t)

	// Issue over control handler.
	ctlRec := httptest.NewRecorder()
	pm.HandleControlIssue(ctlRec, httptest.NewRequest(http.MethodPost, "/pair", nil))
	if ctlRec.Code != http.StatusOK {
		t.Fatalf("control issue: %d %s", ctlRec.Code, ctlRec.Body.String())
	}
	if got := ctlRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var issued PairIssueResponse
	if err := json.Unmarshal(ctlRec.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}

	redeemHTTP := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/ops/pair", strings.NewReader(body))
		rec := httptest.NewRecorder()
		pm.HandleOpsRedeem(rec, req)
		return rec
	}

	// Bad JSON and empty code -> 400.
	if rec := redeemHTTP("{bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d", rec.Code)
	}
	if rec := redeemHTTP(`{"code":"   "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty code status = %d", rec.Code)
	}

	// Wrong codes (short, same length, prefix match) must return identical 401 without leaking valid code.
	wrongShort := redeemHTTP(`{"code":"wrong"}`)
	wrongSameLen := redeemHTTP(`{"code":"` + strings.Repeat("a", len(issued.Code)) + `"}`)
	wrongPrefix := redeemHTTP(`{"code":"` + issued.Code[:16] + strings.Repeat("0", len(issued.Code)-16) + `"}`)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"short":   wrongShort,
		"samelen": wrongSameLen,
		"prefix":  wrongPrefix,
	} {
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: missing no-store", name)
		}
		if rec.Body.String() != wrongShort.Body.String() {
			t.Fatalf("%s: error body differs: %q vs %q", name, rec.Body.String(), wrongShort.Body.String())
		}
		if strings.Contains(rec.Body.String(), issued.Code) || strings.Contains(rec.Body.String(), issued.Code[:8]) {
			t.Fatalf("%s: leaked pairing code in body: %s", name, rec.Body.String())
		}
	}

	// Expire the code and verify error response is indistinguishable from wrong code.
	*now = now.Add(DefaultPairTTL)
	expiredRec := redeemHTTP(`{"code":"` + issued.Code + `"}`)
	if expiredRec.Code != http.StatusUnauthorized || expiredRec.Body.String() != wrongShort.Body.String() {
		t.Fatalf("expired response = %d %q, want identical to wrong code %d %q", expiredRec.Code, expiredRec.Body.String(), wrongShort.Code, wrongShort.Body.String())
	}

	// Control handler rejects --revoke-old without --recover with 400.
	badCtl := httptest.NewRecorder()
	pm.HandleControlIssue(badCtl, httptest.NewRequest(http.MethodPost, "/pair", strings.NewReader(`{"revoke_old":true}`)))
	if badCtl.Code != http.StatusBadRequest {
		t.Fatalf("revoke-old without recover status = %d, want 400", badCtl.Code)
	}

	// Detached manager (server stopping/starting) rejects issue & redeem with 503.
	pm.BindAuth(nil)
	unreadyCtl := httptest.NewRecorder()
	pm.HandleControlIssue(unreadyCtl, httptest.NewRequest(http.MethodPost, "/pair", nil))
	if unreadyCtl.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready issue status = %d, want 503", unreadyCtl.Code)
	}
	if rec := redeemHTTP(`{"code":"abc"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready redeem status = %d, want 503", rec.Code)
	}
}

func TestPairRecoverAmbiguousNameRequiresID(t *testing.T) {
	pm, authSvc, _, _ := newTestPairManager(t)
	a1, err := authSvc.CreateUser("dup", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.CreateUser("dup", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.Issue(PairIssueRequest{Recover: "dup"}); err == nil || !strings.Contains(err.Error(), "用户 ID") {
		t.Fatalf("ambiguous admin name err = %v", err)
	}
	rec, err := pm.Issue(PairIssueRequest{Recover: a1.ID})
	if err != nil || rec.UserID != a1.ID {
		t.Fatalf("recover by ID failed: res=%+v err=%v", rec, err)
	}
}
