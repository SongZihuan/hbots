// Package secret is the encrypted secret store and opaque handle provider.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const keySize, nonceSize, filePerm = 32, 12, 0o600

// Config is the pure Go configuration for the secret subsystem.
type Config struct {
	StorePath  string
	MasterKey  []byte
	PrivateKey []byte
}

// Validate checks secret configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.StorePath) == "" {
		return fmt.Errorf("store_path is required")
	}
	if n := len(c.MasterKey); n != 0 && n != keySize {
		return fmt.Errorf("master_key must be %d bytes", keySize)
	}
	if n := len(c.PrivateKey); n != 0 && n != keySize {
		return fmt.Errorf("private_key must be %d bytes", keySize)
	}
	return nil
}

type Store struct {
	mu     sync.Mutex
	path   string
	master []byte
	priv   *ecdh.PrivateKey
	items  map[string]string
}

func Open(cfg Config) (*Store, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(cfg.StorePath)
	_, storeErr := os.Stat(path)
	if storeErr != nil && !errors.Is(storeErr, os.ErrNotExist) {
		return nil, storeErr
	}
	mustHaveKeys := storeErr == nil
	master, err := loadOrCreateKey(cfg.MasterKey, path+".master", mustHaveKeys)
	if err != nil {
		return nil, err
	}
	privBytes, err := loadOrCreateKey(cfg.PrivateKey, path+".x25519", mustHaveKeys)
	if err != nil {
		return nil, err
	}
	priv, err := ecdh.X25519().NewPrivateKey(privBytes)
	if err != nil {
		return nil, err
	}
	s := &Store{path: path, master: master, priv: priv, items: map[string]string{}}
	return s, s.reload()
}
func (s *Store) PublicKey() []byte { return append([]byte(nil), s.priv.PublicKey().Bytes()...) }
func (s *Store) Set(name, value string) error {
	if name = strings.TrimSpace(name); name == "" {
		return fmt.Errorf("secret name is required")
	}
	return s.update(func() { s.items[name] = value })
}
func (s *Store) SetSealed(name string, sealed []byte) error {
	plain, err := unseal(s.priv, sealed)
	if err != nil {
		return err
	}
	return s.Set(name, plain)
}
func (s *Store) Delete(name string) error {
	return s.update(func() { delete(s.items, strings.TrimSpace(name)) })
}
func (s *Store) update(fn func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := make(map[string]string, len(s.items))
	for k, v := range s.items {
		snap[k] = v
	}
	fn()
	if err := s.persist(); err != nil {
		s.items = snap
		return err
	}
	return nil
}
func (s *Store) ListNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.items))
	for name := range s.items {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
func (s *Store) Has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.items[strings.TrimSpace(name)]
	return ok
}
func (s *Store) Handle(name string) Handle { return Handle{name: strings.TrimSpace(name)} }
func (s *Store) Resolver() Resolver        { return Resolver{store: s} }

type Handle struct{ name string }

func (h Handle) placeholder() string          { return "<secret:" + h.name + ">" }
func (h Handle) String() string               { return h.placeholder() }
func (h Handle) GoString() string             { return h.placeholder() }
func (h Handle) MarshalJSON() ([]byte, error) { return json.Marshal(h.placeholder()) }
func (h Handle) MarshalText() ([]byte, error) { return []byte(h.placeholder()), nil }

type Resolver struct{ store *Store }

func (r Resolver) Get(ctx context.Context, key string) (string, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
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
func (s *Store) reload() error {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s.persist()
	}
	if err != nil {
		return err
	}
	var env struct{ N, C string }
	if err := json.Unmarshal(raw, &env); err != nil {
		return err
	}
	nonce, err := base64.StdEncoding.DecodeString(env.N)
	if err != nil {
		return err
	}
	ct, err := base64.StdEncoding.DecodeString(env.C)
	if err != nil {
		return err
	}
	plain, err := gcmOpen(s.master, nonce, ct, nil)
	if err != nil {
		return err
	}
	var state struct{ Secrets map[string]string }
	if err := json.Unmarshal(plain, &state); err != nil {
		return err
	}
	if state.Secrets != nil {
		s.items = state.Secrets
	}
	return nil
}
func (s *Store) persist() error {
	plain, err := json.Marshal(map[string]any{"secrets": s.items})
	if err != nil {
		return err
	}
	nonce, ct, err := gcmSeal(s.master, plain, nil)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]string{"n": base64.StdEncoding.EncodeToString(nonce), "c": base64.StdEncoding.EncodeToString(ct)})
	if err != nil {
		return err
	}
	return writeFile(s.path, raw)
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
func loadOrCreateKey(injected []byte, path string, mustExist bool) ([]byte, error) {
	if len(injected) == keySize {
		return append([]byte(nil), injected...), nil
	}
	info, err := os.Stat(path)
	if err == nil {
		if info.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("key file permissions too open")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if len(raw) != keySize {
			return nil, fmt.Errorf("invalid key file")
		}
		return raw, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if mustExist {
		return nil, fmt.Errorf("missing key file")
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, writeFile(path, key)
}
func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, filePerm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(path, filePerm)
}
