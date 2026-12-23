package control

import (
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDialAddrRewritesListenWildcards(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{":8080", "127.0.0.1:8080"},
		{"0.0.0.0:9", "127.0.0.1:9"},
		{"[::]:8080", "127.0.0.1:8080"},
		{"127.0.0.1:9000", "127.0.0.1:9000"},
	}
	for _, tc := range cases {
		if got := DialAddr(tc.in); got != tc.want {
			t.Errorf("DialAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveConfigPath(t *testing.T) {
	got, err := ResolveConfigPath(" /tmp/custom.yaml ")
	if err != nil || got != "/tmp/custom.yaml" {
		t.Fatalf("explicit path: got=%q err=%v", got, err)
	}

	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	if _, err := ResolveConfigPath(""); err == nil {
		t.Fatal("expected error when no config file exists")
	}

	botgateCfg := filepath.Join(".botgate", "config.yaml")
	if err := os.MkdirAll(".botgate", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(botgateCfg, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveConfigPath(""); err != nil || got != botgateCfg {
		t.Fatalf("fallback .botgate config: got=%q err=%v", got, err)
	}

	if err := os.WriteFile("config.yaml", []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveConfigPath(""); err != nil || got != "config.yaml" {
		t.Fatalf("cwd config: got=%q err=%v", got, err)
	}
}

func TestServiceStatusAndConfigSummary(t *testing.T) {
	cfgPath, addr := writeTestWorkspace(t)
	svc, err := Open(cfgPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	summary := svc.ConfigSummary()
	if summary.Addr != addr || summary.SecretNamespace != "secret" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if summary.AuthDBPath == "" || summary.SecretDBPath == "" || summary.PipelinesDir == "" || summary.Workspace == "" {
		t.Fatalf("summary missing resolved paths: %+v", summary)
	}

	if st := svc.Status(); st.State != "stopped" || st.Addr != addr {
		t.Fatalf("expected stopped status, got %+v", st)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	defer func() { _ = ln.Close() }()

	if st := svc.Status(); st.State != "running" {
		t.Fatalf("expected running status, got %+v", st)
	}
}

func TestServiceUserAndTokenLifecycle(t *testing.T) {
	cfgPath, _ := writeTestWorkspace(t)
	svc, err := Open(cfgPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	paired, err := svc.PairAdmin("")
	if err != nil {
		t.Fatalf("PairAdmin: %v", err)
	}
	if paired.User.Name != "admin" || paired.Token.Plain == "" || paired.Token.Info.UserID != paired.User.ID {
		t.Fatalf("unexpected PairAdmin result: %+v", paired)
	}

	bot, err := svc.CreateUser("bot", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	users, err := svc.ListUsers()
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("ListUsers len = %d, want 2", len(users))
	}

	botToken, err := svc.IssueToken(bot.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if botToken.Plain == "" || botToken.Info.UserID != bot.ID {
		t.Fatalf("unexpected IssueToken result: %+v", botToken)
	}

	allTokens, err := svc.ListTokens("")
	if err != nil {
		t.Fatalf("ListTokens all: %v", err)
	}
	if len(allTokens) != 2 {
		t.Fatalf("ListTokens all len = %d, want 2", len(allTokens))
	}

	botTokens, err := svc.ListTokens(bot.ID)
	if err != nil {
		t.Fatalf("ListTokens bot: %v", err)
	}
	if len(botTokens) != 1 || botTokens[0].ID != botToken.Info.ID || botTokens[0].Revoked {
		t.Fatalf("unexpected botTokens: %+v", botTokens)
	}

	if err := svc.RevokeToken(botToken.Info.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	botTokens, err = svc.ListTokens(bot.ID)
	if err != nil {
		t.Fatalf("ListTokens after revoke: %v", err)
	}
	if len(botTokens) != 1 || !botTokens[0].Revoked {
		t.Fatalf("expected revoked token, got %+v", botTokens)
	}
}

func TestServiceSecretLifecycle(t *testing.T) {
	cfgPath, _ := writeTestWorkspace(t)
	svc, err := Open(cfgPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if err := svc.SetSecret("alpha", "val-a"); err != nil {
		t.Fatalf("SetSecret alpha: %v", err)
	}
	if err := svc.SetSecret("beta", "val-b"); err != nil {
		t.Fatalf("SetSecret beta: %v", err)
	}
	names, err := svc.ListSecrets()
	if err != nil {
		t.Fatalf("ListSecrets: %v", err)
	}
	if !slices.Contains(names, "alpha") || !slices.Contains(names, "beta") {
		t.Fatalf("ListSecrets = %v", names)
	}

	if err := svc.DeleteSecret("alpha"); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
	names, err = svc.ListSecrets()
	if err != nil {
		t.Fatalf("ListSecrets after delete: %v", err)
	}
	if slices.Contains(names, "alpha") || !slices.Contains(names, "beta") {
		t.Fatalf("ListSecrets after delete = %v", names)
	}
}

func writeTestWorkspace(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"data", "pipelines", "keys"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keys", name), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := "workspace: .\nkernel:\n  pipelines_dir: ./pipelines\nserver:\n  http:\n    addr: \"" + addr + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath, addr
}
