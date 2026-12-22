package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

func TestTokenIssueListRevokeDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.yaml")

	issued, err := execute(t, "token", "issue", "-c", cfg, "--subject", "ops", "--scope", "human")
	if err != nil {
		t.Fatalf("issue: %v\n%s", err, issued)
	}
	plain := extractIssuedToken(t, issued)
	if !strings.HasPrefix(plain, "bg_") {
		t.Fatalf("unexpected token %q", plain)
	}

	listed, err := execute(t, "token", "list", "-c", cfg)
	if err != nil {
		t.Fatalf("list: %v\n%s", err, listed)
	}
	if strings.Contains(listed, plain) {
		t.Fatalf("list leaked plaintext token:\n%s", listed)
	}
	if !strings.Contains(listed, "ops") {
		t.Fatalf("list missing subject:\n%s", listed)
	}
	id := extractTokenID(t, listed, "ops")

	revoked, err := execute(t, "token", "revoke", "-c", cfg, "--id", id)
	if err != nil {
		t.Fatalf("revoke: %v\n%s", err, revoked)
	}
	listed, err = execute(t, "token", "list", "-c", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed, "revoked=true") {
		t.Fatalf("expected revoked status:\n%s", listed)
	}

	deleted, err := execute(t, "token", "delete", "-c", cfg, "--id", id)
	if err != nil {
		t.Fatalf("delete: %v\n%s", err, deleted)
	}
	listed, err = execute(t, "token", "list", "-c", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listed, "subject=ops") || strings.Contains(listed, "id="+id) {
		t.Fatalf("deleted token still listed:\n%s", listed)
	}
}

func TestTokenIssueViaStoreFlag(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	if _, err := workspace.Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "data", "auth.db")
	issued, err := execute(t, "token", "issue", "--store", store, "--subject", "ops", "--scope", "bot")
	if err != nil {
		t.Fatalf("issue --store: %v\n%s", err, issued)
	}
	plain := extractIssuedToken(t, issued)
	listed, err := execute(t, "token", "list", "--store", filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("list --store: %v\n%s", err, listed)
	}
	if strings.Contains(listed, plain) || !strings.Contains(listed, "subject=ops") {
		t.Fatalf("store list = %q", listed)
	}
}

func TestTokenIssueMissingStoreDirectory(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "fresh-data") + string(os.PathSeparator)
	issued, err := execute(t, "token", "issue", "--store", missing, "--subject", "ops", "--scope", "human")
	if err != nil {
		t.Fatalf("issue missing dir: %v\n%s", err, issued)
	}
	inside := filepath.Join(root, "fresh-data", "tokens.json")
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("tokens.json should be inside the missing directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tokens.json")); err == nil {
		t.Fatal("token file was written beside the missing directory")
	}
	listed, err := execute(t, "token", "list", "--store", filepath.Join(root, "fresh-data"))
	if err != nil {
		t.Fatalf("list missing dir: %v\n%s", err, listed)
	}
	if !strings.Contains(listed, "subject=ops") || strings.Contains(listed, extractIssuedToken(t, issued)) {
		t.Fatalf("list = %q", listed)
	}
}

func TestTokenFileBesideAuthDB(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "data", "auth.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		in, want string
		wantErr  bool
	}{
		{in: db, want: filepath.Join(root, "data", "tokens.json")},
		{in: filepath.Join(root, "data", "auth.sqlite"), want: filepath.Join(root, "data", "tokens.json")},
		{in: filepath.Join(root, "new", "auth.sqlite3"), want: filepath.Join(root, "new", "tokens.json")},
		{in: filepath.Join(root, "data"), want: filepath.Join(root, "data", "tokens.json")},
		{in: filepath.Join(root, "absent"), want: filepath.Join(root, "absent", "tokens.json")},
		{in: filepath.Join(root, "absent") + string(os.PathSeparator), want: filepath.Join(root, "absent", "tokens.json")},
		{in: filepath.Join(root, "data") + "/", want: filepath.Join(root, "data", "tokens.json")},
		{in: filepath.Join(root, "data", "tokens.json"), want: filepath.Join(root, "data", "tokens.json")},
		{in: plain, want: filepath.Join(root, "tokens.json")},
		{in: plain + "/", wantErr: true},
	}
	for _, tc := range cases {
		got, err := tokenFileBesideAuthDB(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%q: expected error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTokenRequiresStoreOrConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	out, err := execute(t, "token", "list")
	if err == nil || !strings.Contains(err.Error(), "--store") {
		t.Fatalf("expected missing store error, err=%v out=%s", err, out)
	}
}

func extractIssuedToken(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "bg_") {
			return line
		}
	}
	t.Fatalf("no token in output:\n%s", out)
	return ""
}

func extractTokenID(t *testing.T, listed, subject string) string {
	t.Helper()
	for _, line := range strings.Split(listed, "\n") {
		if !strings.Contains(line, "subject="+subject) {
			continue
		}
		for _, field := range strings.Fields(line) {
			if strings.HasPrefix(field, "id=") {
				return strings.TrimPrefix(field, "id=")
			}
		}
	}
	t.Fatalf("no id for subject %s in:\n%s", subject, listed)
	return ""
}
