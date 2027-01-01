package service_test

import (
	"path/filepath"
	"testing"

	auth "github.com/SongZihuan/hbots/auth/internal/service"
)

func TestChannelBindingCRUDIssueAndPersist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.db")
	svc, err := auth.New(auth.Config{DBPath: path, SignKey: []byte("gateway-signing-key")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	user, err := svc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := svc.PutChannelBinding("telegram", "10001", user.ID); err != nil {
		t.Fatalf("PutChannelBinding: %v", err)
	}
	got, err := svc.GetChannelBinding("telegram", "10001")
	if err != nil || got.UserID != user.ID {
		t.Fatalf("GetChannelBinding = %+v, err=%v", got, err)
	}

	tok, err := svc.IssueBoundPipelineToken("telegram", "10001", "child.bound", map[string]any{"n": 1})
	if err != nil {
		t.Fatalf("IssueBoundPipelineToken: %v", err)
	}
	decoded, err := auth.DecodeSignedContext(tok)
	if err != nil {
		t.Fatalf("DecodeSignedContext: %v", err)
	}
	if decoded.UserID != user.ID || decoded.Issuer != "channel:telegram" || decoded.Capacity != auth.CapacityRequester {
		t.Fatalf("issued ticket = %+v", decoded)
	}
	if _, err := svc.VerifyPipelineContext(tok, "child.bound", map[string]any{"n": 1}); err != nil {
		t.Fatalf("default verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(tok, "child.bound", map[string]any{"n": 1}, "channel:telegram", auth.CapacityRequester); err != nil {
		t.Fatalf("channel requester verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(tok, "child.bound", map[string]any{"n": 1}, "", "approver"); err == nil {
		t.Fatal("bound requester ticket must not satisfy approver")
	}
	if _, err := svc.IssueBoundPipelineToken("telegram", "missing", "child.bound", nil); err == nil {
		t.Fatal("expected unbound external user to fail")
	}
	if _, err := svc.IssueBoundPipelineToken("telegram", "10001", "child.bound", nil); err != nil {
		t.Fatalf("nil inputs should sign: %v", err)
	}

	if _, err := svc.FreezeUser(user.ID); err != nil {
		t.Fatalf("FreezeUser: %v", err)
	}
	if _, err := svc.IssueBoundPipelineToken("telegram", "10001", "child.bound", nil); err == nil {
		t.Fatal("expected frozen bound user to fail")
	}
	if _, err := svc.UnfreezeUser(user.ID); err != nil {
		t.Fatalf("UnfreezeUser: %v", err)
	}

	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := auth.New(auth.Config{DBPath: path, SignKey: []byte("gateway-signing-key")})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	got, err = reopened.GetChannelBinding("telegram", "10001")
	if err != nil || got.UserID != user.ID {
		t.Fatalf("binding lost after restart: %+v, err=%v", got, err)
	}
	if err := reopened.DeleteChannelBinding("telegram", "10001"); err != nil {
		t.Fatalf("DeleteChannelBinding: %v", err)
	}
	if _, err := reopened.GetChannelBinding("telegram", "10001"); err == nil {
		t.Fatal("expected deleted binding to be gone")
	}
	if err := reopened.PutChannelBinding("telegram", "10001", admin.ID); err != nil {
		t.Fatalf("rebind admin: %v", err)
	}
}

func TestChannelBindingClosedStore(t *testing.T) {
	svc, err := auth.New(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("gateway-signing-key")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := svc.InitFirstAdmin("root"); err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	user, err := svc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := svc.PutChannelBinding("telegram", "10001", user.ID); err != nil {
		t.Fatalf("PutChannelBinding: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.GetChannelBinding("telegram", "10001"); err == nil {
		t.Fatal("expected closed store get to fail")
	}
	if err := svc.DeleteChannelBinding("telegram", "10001"); err == nil {
		t.Fatal("expected closed store delete to fail")
	}
}
