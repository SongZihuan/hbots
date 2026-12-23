// Package secret is the encrypted secret store and opaque handle provider.
//
// Callers populate Config in process, including the required 32-byte MasterKey
// and PrivateKey. This package does not read configuration files, environment
// variables, or key sidecar files, and it does not import botgate, hbots, or
// sibling subsystems.
package secret

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

const keySize, nonceSize, filePerm = 32, 12, 0o600

// Config is the pure Go configuration for the secret subsystem.
// MasterKey and PrivateKey are required 32-byte values injected by the caller.
// This package does not read, write, or generate key sidecar files.
type Config struct {
	DBPath     string
	MasterKey  []byte
	PrivateKey []byte
}

// Validate checks secret configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if len(c.MasterKey) != keySize {
		return fmt.Errorf("master_key must be %d bytes", keySize)
	}
	if len(c.PrivateKey) != keySize {
		return fmt.Errorf("private_key must be %d bytes", keySize)
	}
	return nil
}

type Service struct {
	mu     sync.Mutex
	path   string
	db     *sql.DB
	master []byte
	priv   *ecdh.PrivateKey
	items  map[string]string
}

// New opens the encrypted secret store.
func New(cfg Config) (*Service, error) { return Open(cfg) }

// Open opens the encrypted secret store.
func Open(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(cfg.DBPath)
	priv, err := ecdh.X25519().NewPrivateKey(append([]byte(nil), cfg.PrivateKey...))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS secrets (
		name TEXT PRIMARY KEY,
		nonce BLOB NOT NULL,
		ciphertext BLOB NOT NULL
	)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Service{
		path:   path,
		db:     db,
		master: append([]byte(nil), cfg.MasterKey...),
		priv:   priv,
		items:  map[string]string{},
	}
	if err := s.reload(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *Service) PublicKey() []byte { return append([]byte(nil), s.priv.PublicKey().Bytes()...) }
func (s *Service) Set(name, value string) error {
	if name = strings.TrimSpace(name); name == "" {
		return fmt.Errorf("secret name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return err
	}
	if err := s.put(name, value); err != nil {
		return err
	}
	s.items[name] = value
	return chmodStore(s.path)
}
func (s *Service) SetSealed(name string, sealed []byte) error {
	plain, err := unseal(s.priv, sealed)
	if err != nil {
		return err
	}
	return s.Set(name, plain)
}
func (s *Service) Delete(name string) error {
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM secrets WHERE name = ?`, name); err != nil {
		return err
	}
	delete(s.items, name)
	return chmodStore(s.path)
}
func (s *Service) ListNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reload()
	}
	names := make([]string, 0, len(s.items))
	for name := range s.items {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
func (s *Service) Has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reload()
	}
	_, ok := s.items[strings.TrimSpace(name)]
	return ok
}
func (s *Service) Handle(name string) Handle { return Handle{name: strings.TrimSpace(name)} }
func (s *Service) Resolver() Resolver        { return Resolver{store: s} }

type Handle struct{ name string }

func (h Handle) placeholder() string          { return "<secret:" + h.name + ">" }
func (h Handle) String() string               { return h.placeholder() }
func (h Handle) GoString() string             { return h.placeholder() }
func (h Handle) MarshalJSON() ([]byte, error) { return json.Marshal(h.placeholder()) }
func (h Handle) MarshalText() ([]byte, error) { return []byte(h.placeholder()), nil }

type Resolver struct{ store *Service }

func (r Resolver) Get(ctx context.Context, key string) (string, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if r.store.db != nil {
		if err := r.store.reload(); err != nil {
			return "", err
		}
	}
	value, ok := r.store.items[strings.TrimSpace(key)]
	if !ok {
		return "", fmt.Errorf("secret %q not found", key)
	}
	return value, nil
}
func Seal(serverPubKey []byte, plaintext string) ([]byte, error) {
	serverPub, err := ecdh.X25519().NewPublicKey(serverPubKey)
	if err != nil {
		return nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(serverPub)
	if err != nil {
		return nil, err
	}
	ephPub := eph.PublicKey().Bytes()
	key, err := deriveSealKey(shared, ephPub, serverPubKey)
	if err != nil {
		return nil, err
	}
	nonce, ct, err := gcmSeal(key, []byte(plaintext), ephPub)
	if err != nil {
		return nil, err
	}
	return append(append(ephPub, nonce...), ct...), nil
}
func unseal(priv *ecdh.PrivateKey, sealed []byte) (string, error) {
	if len(sealed) < keySize+nonceSize+16 {
		return "", fmt.Errorf("sealed payload is truncated")
	}
	ephPub, nonce, ct := sealed[:keySize], sealed[keySize:keySize+nonceSize], sealed[keySize+nonceSize:]
	peer, err := ecdh.X25519().NewPublicKey(ephPub)
	if err != nil {
		return "", err
	}
	shared, err := priv.ECDH(peer)
	if err != nil {
		return "", err
	}
	key, err := deriveSealKey(shared, ephPub, priv.PublicKey().Bytes())
	if err != nil {
		return "", err
	}
	plain, err := gcmOpen(key, nonce, ct, ephPub)
	return string(plain), err
}
func deriveSealKey(shared, ephPub, serverPub []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, shared, append(append([]byte(nil), ephPub...), serverPub...), "hbots/secret/seal", keySize)
}
func (s *Service) reload() error {
	if s.db == nil {
		return fmt.Errorf("secret store is closed")
	}
	rows, err := s.db.Query(`SELECT name, nonce, ciphertext FROM secrets`)
	if err != nil {
		return err
	}
	items := map[string]string{}
	for rows.Next() {
		var name string
		var nonce, ciphertext []byte
		if err := rows.Scan(&name, &nonce, &ciphertext); err != nil {
			_ = rows.Close()
			return err
		}
		plain, err := gcmOpen(s.master, nonce, ciphertext, []byte(name))
		if err != nil {
			_ = rows.Close()
			return err
		}
		items[name] = string(plain)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	s.items = items
	return nil
}
func (s *Service) put(name, value string) error {
	nonce, ct, err := gcmSeal(s.master, []byte(value), []byte(name))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO secrets(name, nonce, ciphertext) VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET nonce = excluded.nonce, ciphertext = excluded.ciphertext`, name, nonce, ct)
	return err
}
func (s *Service) ready() error {
	if s.db == nil {
		return fmt.Errorf("secret store is closed")
	}
	return nil
}

func chmodStore(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, filePerm); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
func gcmSeal(key, plaintext, aad []byte) ([]byte, []byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, gcm.Seal(nil, nonce, plaintext, aad), nil
}
func gcmOpen(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("invalid nonce size")
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}
func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
