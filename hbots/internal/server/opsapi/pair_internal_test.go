package opsapi

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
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

type faultPairAuth struct {
	base       pairAuth
	issueToken func(userID string, next func(string) (string, pairToken, error)) (string, pairToken, error)
	listTokens func(userID string, next func(string) ([]pairToken, error)) ([]pairToken, error)
	revoke     func(id string, next func(string) error) error
}

func (f *faultPairAuth) ListUsers() ([]commonopsapi.User, error) { return f.base.ListUsers() }
func (f *faultPairAuth) CreateUser(name string, roles []string) (commonopsapi.User, error) {
	return f.base.CreateUser(name, roles)
}
func (f *faultPairAuth) IssueToken(userID string) (string, pairToken, error) {
	if f.issueToken != nil {
		return f.issueToken(userID, f.base.IssueToken)
	}
	return f.base.IssueToken(userID)
}
func (f *faultPairAuth) ListTokens(userID string) ([]pairToken, error) {
	if f.listTokens != nil {
		return f.listTokens(userID, f.base.ListTokens)
	}
	return f.base.ListTokens(userID)
}
func (f *faultPairAuth) RevokeToken(id string) error {
	if f.revoke != nil {
		return f.revoke(id, f.base.RevokeToken)
	}
	return f.base.RevokeToken(id)
}

func TestPairBootstrapIssueTokenFailureRetryAndSingleUse(t *testing.T) {
	pm, authSvc, _, _ := newTestPairManager(t)
	issued, err := pm.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}

	injected := errors.New("simulated issue token write failure")
	failOnce := true
	pm.auth = &faultPairAuth{
		base: authServiceAdapter{svc: authSvc},
		issueToken: func(userID string, next func(string) (string, pairToken, error)) (string, pairToken, error) {
			if failOnce {
				failOnce = false
				return "", pairToken{}, injected
			}
			return next(userID)
		},
	}

	// First redeem creates admin, then fails during IssueToken.
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code, Name: "root"}); !errors.Is(err, injected) {
		t.Fatalf("first redeem err = %v, want %v", err, injected)
	}

	// Default bootstrap pairing must not be deadlocked while the created admin has no delivered token.
	if _, err := pm.Issue(commonopsapi.PairIssueRequest{}); err != nil {
		t.Fatalf("default issue after failed bootstrap token issuance should succeed, got: %v", err)
	}

	// Retry with the same code succeeds and reuses the already-created admin.
	res, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code, Name: "root"})
	if err != nil {
		t.Fatalf("retry redeem failed: %v", err)
	}
	users, err := authSvc.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 || users[0].ID != res.User.ID || users[0].Status != "active" {
		t.Fatalf("users = %+v, want single active admin %s", users, res.User.ID)
	}
	verified, err := authSvc.VerifyToken(res.Token)
	if err != nil || verified.ID != res.User.ID {
		t.Fatalf("VerifyToken failed: user=%+v err=%v", verified, err)
	}
	tokens, err := authSvc.ListTokens(res.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0].Revoked {
		t.Fatalf("tokens = %+v, want single active token", tokens)
	}

	// Code is now consumed; reusing it must fail, and default pairing is now rejected.
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, ErrPairInvalidCode) {
		t.Fatalf("reuse after retry success err = %v, want ErrPairInvalidCode", err)
	}
	if _, err := pm.Issue(commonopsapi.PairIssueRequest{}); !errors.Is(err, ErrPairAdminExists) {
		t.Fatalf("default issue after bootstrap completion err = %v, want ErrPairAdminExists", err)
	}
}

func TestPairBootstrapRefusesReuseOncePendingAdminHasToken(t *testing.T) {
	pm, authSvc, _, _ := newTestPairManager(t)
	issued, err := pm.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatal(err)
	}

	injected := errors.New("simulated issue token write failure")
	failOnce := true
	pm.auth = &faultPairAuth{
		base: authServiceAdapter{svc: authSvc},
		issueToken: func(userID string, next func(string) (string, pairToken, error)) (string, pairToken, error) {
			if failOnce {
				failOnce = false
				return "", pairToken{}, injected
			}
			return next(userID)
		},
	}

	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code, Name: "root"}); !errors.Is(err, injected) {
		t.Fatalf("first redeem err = %v, want %v", err, injected)
	}
	users, err := authSvc.ListUsers()
	if err != nil || len(users) != 1 {
		t.Fatalf("expected 1 created admin, got users=%+v err=%v", users, err)
	}
	// Issue a token out-of-band for that admin; bootstrap code must now refuse to reuse it.
	if _, _, err := authSvc.IssueToken(users[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, ErrPairAdminExists) {
		t.Fatalf("bootstrap retry after out-of-band token err = %v, want ErrPairAdminExists", err)
	}
	if _, err := pm.Issue(commonopsapi.PairIssueRequest{}); !errors.Is(err, ErrPairAdminExists) {
		t.Fatalf("default issue after out-of-band token err = %v, want ErrPairAdminExists", err)
	}
}

func TestPairRecoverRevokeOldFailureRollbackRetryAndSingleUse(t *testing.T) {
	pm, authSvc, _, _ := newTestPairManager(t)
	admin, err := authSvc.CreateUser("ops-admin", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	oldTok1, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldTok2, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	bot, err := authSvc.CreateUser("worker", []string{"bot"})
	if err != nil {
		t.Fatal(err)
	}
	botTok, _, err := authSvc.IssueToken(bot.ID)
	if err != nil {
		t.Fatal(err)
	}

	issued, err := pm.Issue(commonopsapi.PairIssueRequest{Recover: admin.ID, RevokeOld: true})
	if err != nil {
		t.Fatal(err)
	}

	injectedList := errors.New("simulated list tokens failure")
	injectedRevoke := errors.New("simulated revoke failure")
	failListOnce := true
	revokeCalls := 0
	var undeliveredPlain string
	pm.auth = &faultPairAuth{
		base: authServiceAdapter{svc: authSvc},
		listTokens: func(userID string, next func(string) ([]pairToken, error)) ([]pairToken, error) {
			if failListOnce {
				failListOnce = false
				return nil, injectedList
			}
			return next(userID)
		},
		issueToken: func(userID string, next func(string) (string, pairToken, error)) (string, pairToken, error) {
			plain, info, err := next(userID)
			if err == nil && undeliveredPlain == "" {
				undeliveredPlain = plain
			}
			return plain, info, err
		},
		revoke: func(id string, next func(string) error) error {
			revokeCalls++
			// 1st revoke succeeds (oldTok1), 2nd fails (oldTok2), 3rd is rollback of newly issued token (succeeds).
			if revokeCalls == 2 {
				return injectedRevoke
			}
			return next(id)
		},
	}

	// Failure #1: ListTokens fails before any token is issued.
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, injectedList) {
		t.Fatalf("list failure redeem err = %v, want %v", err, injectedList)
	}
	if undeliveredPlain != "" {
		t.Fatal("ListTokens failure should not have issued a new token")
	}

	// Failure #2: IssueToken succeeds, first old token revoked, second revoke fails -> new token must be rolled back.
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, injectedRevoke) {
		t.Fatalf("revoke failure redeem err = %v, want %v", err, injectedRevoke)
	}
	if undeliveredPlain == "" {
		t.Fatal("expected undelivered token to be captured on second attempt")
	}
	if _, err := authSvc.VerifyToken(undeliveredPlain); err == nil {
		t.Fatal("undelivered newly issued token must be revoked after --revoke-old failure")
	}
	midTokens, err := authSvc.ListTokens(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	activeMid := 0
	for _, tok := range midTokens {
		if !tok.Revoked {
			activeMid++
		}
	}
	if activeMid != 1 {
		t.Fatalf("active tokens after partial revoke rollback = %d, want 1 (remaining old token only)", activeMid)
	}

	// Retry #3: succeeds, revokes remaining old token, delivers a valid token, reports total 2 old tokens revoked.
	res, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code})
	if err != nil {
		t.Fatalf("retry redeem failed: %v", err)
	}
	if res.RevokedOldTokens != 2 {
		t.Fatalf("RevokedOldTokens = %d, want 2", res.RevokedOldTokens)
	}
	for i, tok := range []string{oldTok1, oldTok2, undeliveredPlain} {
		if _, err := authSvc.VerifyToken(tok); err == nil {
			t.Fatalf("token #%d should be revoked", i)
		}
	}
	if _, err := authSvc.VerifyToken(res.Token); err != nil {
		t.Fatalf("delivered token invalid: %v", err)
	}
	if _, err := authSvc.VerifyToken(botTok); err != nil {
		t.Fatalf("unrelated bot token should remain valid: %v", err)
	}

	// Reusing the code after retry success must be rejected.
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, ErrPairInvalidCode) {
		t.Fatalf("reuse after retry success err = %v, want ErrPairInvalidCode", err)
	}
}

func TestPairRecoverRevokeOldDoubleFailureCleansOrphanOnRetry(t *testing.T) {
	pm, authSvc, _, _ := newTestPairManager(t)
	admin, err := authSvc.CreateUser("ops-admin", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	oldTok1, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldTok2, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := pm.Issue(commonopsapi.PairIssueRequest{Recover: admin.ID, RevokeOld: true})
	if err != nil {
		t.Fatal(err)
	}

	injected := errors.New("simulated persistent revoke failure")
	revokeCalls := 0
	var orphanPlain string
	pm.auth = &faultPairAuth{
		base: authServiceAdapter{svc: authSvc},
		issueToken: func(userID string, next func(string) (string, pairToken, error)) (string, pairToken, error) {
			plain, info, err := next(userID)
			if err == nil && orphanPlain == "" {
				orphanPlain = plain
			}
			return plain, info, err
		},
		revoke: func(id string, next func(string) error) error {
			revokeCalls++
			// 2nd call fails oldTok2; 3rd call ALSO fails rollback of newly issued token.
			if revokeCalls == 2 || revokeCalls == 3 {
				return injected
			}
			return next(id)
		},
	}

	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, injected) {
		t.Fatalf("double-failure redeem err = %v, want %v", err, injected)
	}

	// Retry must clean up both remaining oldTok2 AND the orphan token without miscounting RevokedOldTokens.
	res, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code})
	if err != nil {
		t.Fatalf("retry redeem failed: %v", err)
	}
	if res.RevokedOldTokens != 2 {
		t.Fatalf("RevokedOldTokens = %d, want 2", res.RevokedOldTokens)
	}
	for i, tok := range []string{oldTok1, oldTok2, orphanPlain} {
		if _, err := authSvc.VerifyToken(tok); err == nil {
			t.Fatalf("token #%d should be revoked after retry", i)
		}
	}
	if _, err := authSvc.VerifyToken(res.Token); err != nil {
		t.Fatalf("delivered token invalid: %v", err)
	}
	if _, err := pm.Redeem(commonopsapi.PairRedeemRequest{Code: issued.Code}); !errors.Is(err, ErrPairInvalidCode) {
		t.Fatalf("reuse after retry success err = %v, want ErrPairInvalidCode", err)
	}
}
