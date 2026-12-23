package service_test

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	secret "github.com/SongZihuan/hbots/secret/internal/service"
	_ "modernc.org/sqlite"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	master, priv := testKeys(t)
	if err := (secret.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (secret.Config{DBPath: "   ", MasterKey: master, PrivateKey: priv}).Validate(); err == nil {
		t.Fatal("expected blank db_path to fail Validate")
	}
	if err := (secret.Config{DBPath: "./data/secrets.db"}).Validate(); err == nil {
		t.Fatal("expected missing master_key and private_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "s", PrivateKey: priv}).Validate(); err == nil {
		t.Fatal("expected missing master_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "s", MasterKey: master}).Validate(); err == nil {
		t.Fatal("expected missing private_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "s", MasterKey: []byte("short"), PrivateKey: priv}).Validate(); err == nil {
		t.Fatal("expected short master_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "s", MasterKey: master, PrivateKey: []byte("short")}).Validate(); err == nil {
		t.Fatal("expected short private_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "s", MasterKey: append(master, 0x00), PrivateKey: priv}).Validate(); err == nil {
		t.Fatal("expected oversized master_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "s", MasterKey: master, PrivateKey: append(priv, 0x00)}).Validate(); err == nil {
		t.Fatal("expected oversized private_key to fail Validate")
	}
	if err := (secret.Config{DBPath: "./data/secrets.db", MasterKey: master, PrivateKey: priv}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
}

func TestClosedStoreDoesNotPanicOnRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.db")
	store, err := secret.Open(validConfig(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("api_token", "keep"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if !store.Has("api_token") || len(store.ListNames()) != 1 {
		t.Fatal("closed store should keep last snapshot without panicking")
	}
	if _, err := store.Resolver().Get(context.Background(), "api_token"); err != nil {
		t.Fatalf("closed store Get: %v", err)
	}
}

func TestReloadSeesSecretChangesFromAnotherHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.db")
	cfg := validConfig(t, path)
	server, err := secret.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	cli, err := secret.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if err := cli.Set("api_token", "rotated"); err != nil {
		t.Fatal(err)
	}
	got, err := server.Resolver().Get(context.Background(), "api_token")
	if err != nil || got != "rotated" {
		t.Fatalf("running handle missed secret update: %q %v", got, err)
	}
	if err := cli.Delete("api_token"); err != nil {
		t.Fatal(err)
	}
	if server.Has("api_token") {
		t.Fatal("running handle still has deleted secret")
	}
}

func TestOpenRequiresInjectedKeys(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.db")
	if _, err := secret.Open(secret.Config{DBPath: path}); err == nil {
		t.Fatal("expected Open to fail without injected keys")
	}
	assertNoKeySidecars(t, path)
}

func TestOpenDoesNotWriteKeySidecars(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "secrets.db")
	store, err := secret.Open(validConfig(t, path))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	assertNoKeySidecars(t, path)
}

func TestSealRoundTripAndTamper(t *testing.T) {
	t.Parallel()

	store := openStore(t, secret.Config{})
	plain := "ghp_live_token_value"
	sealed, err := secret.Seal(store.PublicKey(), plain)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if bytes.Contains(sealed, []byte(plain)) {
		t.Fatal("sealed payload contains plaintext")
	}
	if err := store.SetSealed("github_token", sealed); err != nil {
		t.Fatalf("SetSealed: %v", err)
	}
	got, err := store.Resolver().Get(context.Background(), "github_token")
	if err != nil {
		t.Fatalf("Resolver.Get: %v", err)
	}
	if got != plain {
		t.Fatalf("got %q, want %q", got, plain)
	}

	if _, err := secret.Seal([]byte("too-short"), plain); err == nil {
		t.Fatal("expected Seal to reject a short public key")
	}
	other, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := secret.Seal(other.PublicKey().Bytes(), plain)
	if err != nil {
		t.Fatalf("Seal with other key: %v", err)
	}
	if err := store.SetSealed("github_token", wrong); err == nil {
		t.Fatal("expected SetSealed to reject ciphertext sealed to another public key")
	}

	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 0xff
	if err := store.SetSealed("github_token", tampered); err == nil {
		t.Fatal("expected SetSealed to reject tampered ciphertext")
	}
}

func TestEncryptedPersistReloadAndNoPlaintextOnDisk(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.db")
	cfg := validConfig(t, path)
	store, err := secret.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	secretValue := "plain-secret-should-not-hit-disk"
	if err := store.Set("api_key", secretValue); err != nil {
		t.Fatalf("Set: %v", err)
	}

	assertNoPlaintextOnDisk(t, path, secretValue)
	assertCiphertextRow(t, path, "api_key", secretValue)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("store perm = %o, want 0600", info.Mode().Perm())
	}
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		info, err := os.Stat(sidecar)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm = %o, want 0600", sidecar, info.Mode().Perm())
		}
	}
	assertNoKeySidecars(t, path)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reloaded, err := secret.Open(cfg)
	if err != nil {
		t.Fatalf("reload Open: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	if !reloaded.Has("api_key") {
		t.Fatal("expected reloaded store to retain api_key")
	}
	got, err := reloaded.Resolver().Get(context.Background(), "api_key")
	if err != nil {
		t.Fatalf("reloaded Get: %v", err)
	}
	if got != secretValue {
		t.Fatalf("reloaded value = %q", got)
	}
}

func TestInjectedKeysReload(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.db")
	cfg := validConfig(t, path)
	store, err := secret.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.Set("db", "injected-secret"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reloaded, err := secret.Open(cfg)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	got, err := reloaded.Resolver().Get(context.Background(), "db")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "injected-secret" {
		t.Fatalf("got %q", got)
	}
	assertNoKeySidecars(t, path)
}

func TestWriteOnlyManagementAndHandleRedaction(t *testing.T) {
	t.Parallel()

	store := openStore(t, secret.Config{})
	if err := store.Set("bot_token", "super-secret"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if !store.Has("bot_token") {
		t.Fatal("Has should report bot_token")
	}
	if names := store.ListNames(); len(names) != 1 || names[0] != "bot_token" {
		t.Fatalf("ListNames = %v", names)
	}

	storeType := reflect.TypeOf(store)
	if _, ok := storeType.MethodByName("Get"); ok {
		t.Fatal("Service must not expose a management Get method")
	}

	h := store.Handle("bot_token")
	want := "<secret:bot_token>"
	if h.String() != want {
		t.Fatalf("String = %q", h.String())
	}
	if h.GoString() != want {
		t.Fatalf("GoString = %q", h.GoString())
	}
	if fmt.Sprintf("%s %#v", h, h) != want+" "+want {
		t.Fatalf("fmt leaked handle: %s %#v", h, h)
	}
	js, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var decoded string
	if err := json.Unmarshal(js, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != want {
		t.Fatalf("MarshalJSON = %s", js)
	}
	text, err := h.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if string(text) != want {
		t.Fatalf("MarshalText = %s", text)
	}
	if strings.Contains(h.String()+string(js)+string(text), "super-secret") {
		t.Fatal("handle serialization leaked plaintext")
	}

	if err := store.Delete("bot_token"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if store.Has("bot_token") {
		t.Fatal("Has should be false after Delete")
	}
}

func TestResolverSecretLookupSignature(t *testing.T) {
	t.Parallel()

	store := openStore(t, secret.Config{})
	if err := store.Set("hook", "resolver-secret"); err != nil {
		t.Fatal(err)
	}

	var lookup interface {
		Get(ctx context.Context, key string) (string, error)
	} = store.Resolver()
	got, err := lookup.Get(context.Background(), "hook")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "resolver-secret" {
		t.Fatalf("got %q", got)
	}
	if _, err := lookup.Get(context.Background(), "missing"); err == nil {
		t.Fatal("expected missing secret to fail")
	}
}

func TestReloadRejectsMalformedNonce(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.db")
	cfg := validConfig(t, path)
	store, err := secret.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO secrets(name, nonce, ciphertext) VALUES(?, ?, ?)`, "broken", []byte("short"), []byte("ciphertext-bytes!!")); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("Open panicked on malformed nonce: %v", rec)
		}
	}()
	if _, err := secret.Open(cfg); err == nil {
		t.Fatal("expected malformed nonce to fail Open")
	}
}

func TestOpenRejectsStoreStatErrorWithoutCreatingKeys(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "secrets.db")
	if _, err := secret.Open(validConfig(t, path)); err == nil {
		t.Fatal("expected Open to fail when DBPath parent is a file")
	}
	assertNoKeySidecars(t, path)
}

func TestClose(t *testing.T) {
	t.Parallel()

	store := openStore(t, secret.Config{})
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func openStore(t *testing.T, cfg secret.Config) *secret.Service {
	t.Helper()
	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(t.TempDir(), "secrets.db")
	}
	if len(cfg.MasterKey) == 0 || len(cfg.PrivateKey) == 0 {
		master, priv := testKeys(t)
		if len(cfg.MasterKey) == 0 {
			cfg.MasterKey = master
		}
		if len(cfg.PrivateKey) == 0 {
			cfg.PrivateKey = priv
		}
	}
	store, err := secret.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func validConfig(t *testing.T, path string) secret.Config {
	t.Helper()
	master, priv := testKeys(t)
	return secret.Config{DBPath: path, MasterKey: master, PrivateKey: priv}
}

func testKeys(t *testing.T) ([]byte, []byte) {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Repeat([]byte{0x11}, 32), priv.Bytes()
}

func assertNoKeySidecars(t *testing.T, path string) {
	t.Helper()
	if path == "" {
		return
	}
	if _, err := os.Stat(path + ".master"); err == nil {
		t.Fatal("master sidecar should not be created")
	}
	if _, err := os.Stat(path + ".x25519"); err == nil {
		t.Fatal("private key sidecar should not be created")
	}
}

func assertNoPlaintextOnDisk(t *testing.T, path, secretValue string) {
	t.Helper()
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		raw, err := os.ReadFile(candidate)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("ReadFile %s: %v", candidate, err)
		}
		if bytes.Contains(raw, []byte(secretValue)) {
			t.Fatalf("%s contains plaintext", candidate)
		}
	}
}

func assertCiphertextRow(t *testing.T, path, name, secretValue string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var nonce, ciphertext []byte
	if err := db.QueryRow(`SELECT nonce, ciphertext FROM secrets WHERE name = ?`, name).Scan(&nonce, &ciphertext); err != nil {
		_ = db.Close()
		t.Fatalf("query secrets row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if len(nonce) == 0 || len(ciphertext) == 0 {
		t.Fatal("expected nonce and ciphertext blobs")
	}
	if bytes.Contains(nonce, []byte(secretValue)) || bytes.Contains(ciphertext, []byte(secretValue)) {
		t.Fatal("secrets row contains plaintext")
	}
}
