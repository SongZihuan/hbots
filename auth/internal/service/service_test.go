package service_test

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	auth "github.com/SongZihuan/hbots/auth/internal/service"
	_ "modernc.org/sqlite"
)

func openService(t *testing.T) (*auth.Service, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.db")
	svc, err := auth.New(auth.Config{DBPath: path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, path
}

func TestReloadSeesTokenChangesFromAnotherHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.db")
	server, err := auth.New(auth.Config{DBPath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	admin, err := server.InitFirstAdmin("root")
	if err != nil {
		t.Fatal(err)
	}
	cli, err := auth.New(auth.Config{DBPath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	plain, info, err := cli.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.VerifyToken(plain); err != nil {
		t.Fatalf("running handle missed newly issued token: %v", err)
	}
	if err := cli.RevokeToken(info.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.VerifyToken(plain); err == nil {
		t.Fatal("running handle still accepted revoked token")
	}
}

func TestListUsersReturnsClonedIdentities(t *testing.T) {
	svc, _ := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	users, err := svc.ListUsers()
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(users) != 1 || users[0].ID != admin.ID || users[0].Name != "root" {
		t.Fatalf("ListUsers = %#v", users)
	}
	users[0].Name = "mutated"
	again, err := svc.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	if again[0].Name != "root" {
		t.Fatal("ListUsers must return cloned users")
	}
}

func TestInitFirstAdminAndRejectReentry(t *testing.T) {
	svc, _ := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	if admin.ID == "" || admin.Name != "root" || admin.Status != auth.StatusActive {
		t.Fatalf("unexpected admin: %#v", admin)
	}
	if len(admin.Roles) != 1 || admin.Roles[0] != auth.RoleAdmin {
		t.Fatalf("expected admin role, got %#v", admin.Roles)
	}
	if _, err := svc.InitFirstAdmin("other"); err == nil {
		t.Fatal("expected repeated InitFirstAdmin to fail")
	}
}

func TestCreateFirstUserOnEmptyStoreBecomesAdmin(t *testing.T) {
	svc, _ := openService(t)
	user, err := svc.CreateUser("pair", []string{"bot", "bot", "ops"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if user.ID == "" || user.Status != auth.StatusActive {
		t.Fatalf("unexpected user: %#v", user)
	}
	if got := strings.Join(user.Roles, ","); got != "admin,bot,ops" {
		t.Fatalf("expected sorted unique roles with admin, got %q", got)
	}
	if _, err := svc.InitFirstAdmin("late"); err == nil {
		t.Fatal("expected InitFirstAdmin after first user to fail")
	}
}

func TestCreateRenameRolesFreezeUnfreezeAndLastAdminGuard(t *testing.T) {
	svc, _ := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	bot, err := svc.CreateUser("worker", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if bot.ID == admin.ID {
		t.Fatal("expected distinct generated IDs")
	}

	renamed, err := svc.RenameUser(bot.ID, "worker-2")
	if err != nil {
		t.Fatalf("RenameUser: %v", err)
	}
	if renamed.ID != bot.ID || renamed.Name != "worker-2" {
		t.Fatalf("rename mutated identity: %#v", renamed)
	}

	updated, err := svc.SetRoles(bot.ID, []string{"ops", "bot", "ops"})
	if err != nil {
		t.Fatalf("SetRoles: %v", err)
	}
	if got := strings.Join(updated.Roles, ","); got != "bot,ops" {
		t.Fatalf("expected sorted unique roles, got %q", got)
	}
	if _, err := svc.SetRoles(bot.ID, nil); err == nil {
		t.Fatal("expected empty roles to fail")
	}

	if _, err := svc.FreezeUser(admin.ID); err == nil {
		t.Fatal("expected freezing the last active admin to fail")
	}
	if _, err := svc.SetRoles(admin.ID, []string{"ops"}); err == nil {
		t.Fatal("expected demoting the last active admin to fail")
	}

	frozen, err := svc.FreezeUser(bot.ID)
	if err != nil {
		t.Fatalf("FreezeUser: %v", err)
	}
	if frozen.Status != auth.StatusFrozen {
		t.Fatalf("expected frozen status, got %#v", frozen)
	}
	active, err := svc.UnfreezeUser(bot.ID)
	if err != nil {
		t.Fatalf("UnfreezeUser: %v", err)
	}
	if active.Status != auth.StatusActive {
		t.Fatalf("expected active status, got %#v", active)
	}

	second, err := svc.CreateUser("backup", []string{auth.RoleAdmin})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if _, err := svc.FreezeUser(admin.ID); err != nil {
		t.Fatalf("FreezeUser with remaining admin: %v", err)
	}
	if _, err := svc.SetRoles(second.ID, []string{"ops"}); err == nil {
		t.Fatal("expected demoting the remaining active admin to fail")
	}
}

func TestTokenIssueVerifyFreezeAndRevoke(t *testing.T) {
	svc, path := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, meta, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if plain == "" || meta.ID == "" || meta.UserID != admin.ID || meta.Revoked {
		t.Fatalf("unexpected issue result: plain empty=%v meta=%#v", plain == "", meta)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), plain) {
		t.Fatal("plaintext token must not be persisted")
	}

	got, err := svc.VerifyToken(plain)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	if got.ID != admin.ID || got.Name != "root" {
		t.Fatalf("unexpected verified user: %#v", got)
	}
	got.Name = "mutated"
	again, err := svc.VerifyToken(plain)
	if err != nil {
		t.Fatalf("VerifyToken copy: %v", err)
	}
	if again.Name != "root" {
		t.Fatal("VerifyToken must return a copy")
	}

	listed, err := svc.ListTokens(admin.ID)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != meta.ID {
		t.Fatalf("unexpected list: %#v", listed)
	}
	encoded, err := json.Marshal(listed[0])
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(encoded), plain) || strings.Contains(strings.ToLower(string(encoded)), "hash") {
		t.Fatalf("token metadata leaked secret material: %s", encoded)
	}

	if _, err := svc.CreateUser("ops", []string{"ops"}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ops, err := svc.CreateUser("ops-bot", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	opsPlain, _, err := svc.IssueToken(ops.ID)
	if err != nil {
		t.Fatalf("IssueToken ops: %v", err)
	}
	if _, err := svc.FreezeUser(ops.ID); err != nil {
		t.Fatalf("FreezeUser: %v", err)
	}
	if _, err := svc.VerifyToken(opsPlain); err == nil {
		t.Fatal("expected frozen user token to fail")
	}

	if err := svc.RevokeToken(meta.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := svc.VerifyToken(plain); err == nil {
		t.Fatal("expected revoked token to fail")
	}
}

func TestReloadRestoresUsersAndTokens(t *testing.T) {
	svc, path := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, meta, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600, got %o", info.Mode().Perm())
	}

	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reloaded, err := auth.New(auth.Config{DBPath: path})
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	got, err := reloaded.VerifyToken(plain)
	if err != nil {
		t.Fatalf("VerifyToken after reload: %v", err)
	}
	if got.ID != admin.ID || got.Roles[0] != auth.RoleAdmin {
		t.Fatalf("unexpected reloaded user: %#v", got)
	}
	listed, err := reloaded.ListTokens(admin.ID)
	if err != nil {
		t.Fatalf("ListTokens after reload: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != meta.ID || listed[0].Revoked {
		t.Fatalf("unexpected reloaded tokens: %#v", listed)
	}
	if _, err := reloaded.InitFirstAdmin("again"); err == nil {
		t.Fatal("expected reloaded store to reject InitFirstAdmin")
	}
}

func TestRejectedUpdateKeepsMemoryWhenStoreFileMissing(t *testing.T) {
	svc, path := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, meta, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := svc.FreezeUser(admin.ID); err == nil {
		t.Fatal("expected last-admin freeze to fail")
	}
	if _, err := svc.SetRoles(admin.ID, []string{"ops"}); err == nil {
		t.Fatal("expected last-admin demotion to fail")
	}
	got, err := svc.VerifyToken(plain)
	if err != nil {
		t.Fatalf("VerifyToken after rejected update: %v", err)
	}
	if got.ID != admin.ID || got.Status != auth.StatusActive {
		t.Fatalf("rejected update wiped memory state: %#v", got)
	}
	listed, err := svc.ListTokens(admin.ID)
	if err != nil {
		t.Fatalf("ListTokens after rejected update: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != meta.ID {
		t.Fatalf("rejected update wiped token metadata: %#v", listed)
	}
}

func TestReloadListTokensOrdersByCreatedAtDespiteNanoWidth(t *testing.T) {
	svc, path := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	_, first, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken first: %v", err)
	}
	_, second, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken second: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("Open sqlite: %v", err)
	}
	// RFC3339Nano omits trailing zeros, so "....00Z" sorts after "....00.1Z" as text.
	if _, err := db.Exec(`UPDATE tokens SET created_at = ? WHERE id = ?`, "2026-12-22T08:00:00Z", first.ID); err != nil {
		t.Fatalf("update first created_at: %v", err)
	}
	if _, err := db.Exec(`UPDATE tokens SET created_at = ? WHERE id = ?`, "2026-12-22T08:00:00.1Z", second.ID); err != nil {
		t.Fatalf("update second created_at: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	reloaded, err := auth.New(auth.Config{DBPath: path})
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	listed, err := reloaded.ListTokens(admin.ID)
	if err != nil {
		t.Fatalf("ListTokens after reload: %v", err)
	}
	if len(listed) != 2 || listed[0].ID != first.ID || listed[1].ID != second.ID {
		t.Fatalf("expected creation order after reload, got %#v", listed)
	}
	if !listed[0].CreatedAt.Before(listed[1].CreatedAt) {
		t.Fatalf("expected parsed CreatedAt order, got %s then %s", listed[0].CreatedAt, listed[1].CreatedAt)
	}
}

func TestCloseReleasesSQLiteLockFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.db")
	svc, err := auth.New(auth.Config{DBPath: path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := svc.InitFirstAdmin("root"); err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(path + suffix); err == nil {
			t.Fatalf("expected Close to release %s", suffix)
		} else if !os.IsNotExist(err) {
			t.Fatalf("Stat %s: %v", suffix, err)
		}
	}
}

func TestConcurrentIssueAndVerify(t *testing.T) {
	svc, _ := openService(t)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	const n = 8
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			plain, _, err := svc.IssueToken(admin.ID)
			if err != nil {
				errCh <- err
				return
			}
			_, err = svc.VerifyToken(plain)
			errCh <- err
		}()
	}
	for i := 0; i < n; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent token op: %v", err)
		}
	}
	listed, err := svc.ListTokens(admin.ID)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(listed) != n {
		t.Fatalf("expected %d tokens, got %d", n, len(listed))
	}
}
