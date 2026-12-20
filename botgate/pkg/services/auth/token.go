package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

const tokenFileMode = 0o600

// TokenInfo is redacted token metadata for list operations.
type TokenInfo struct {
	ID        string    `json:"id"`
	Subject   string    `json:"subject"`
	Scopes    []string  `json:"scopes"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

type storedToken struct {
	TokenInfo
	Hash string `json:"hash"`
}

// TokenStore persists hashed local static tokens in a 0600 JSON file.
type TokenStore struct {
	path string
	mu   sync.Mutex
}

// OpenTokenStore loads path. A missing file is treated as an empty store.
func OpenTokenStore(path string) (*TokenStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("token store path is required")
	}
	s := &TokenStore{path: path}
	_, err := s.load()
	return s, err
}

// GenerateToken returns a high-entropy local token. Callers must not log the plaintext.
func GenerateToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return "bg_" + hex.EncodeToString(buf[:]), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s *TokenStore) load() ([]storedToken, error) {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read token store: %w", err)
	}
	var file struct {
		Tokens []storedToken `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse token store: %w", err)
	}
	return file.Tokens, nil
}

func (s *TokenStore) save(tokens []storedToken) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create token store dir: %w", err)
	}
	raw, err := json.MarshalIndent(struct {
		Tokens []storedToken `json:"tokens"`
	}{tokens}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, tokenFileMode); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace token store: %w", err)
	}
	return os.Chmod(s.path, tokenFileMode)
}

func copyScopes(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return append([]string{}, in...)
}

func publicInfo(rec storedToken) TokenInfo {
	return TokenInfo{ID: rec.ID, Subject: rec.Subject, Scopes: copyScopes(rec.Scopes), CreatedAt: rec.CreatedAt, Revoked: rec.Revoked}
}

// Issue creates a token, persists only its hash, and returns the plaintext once.
func (s *TokenStore) Issue(_ context.Context, subject string, scopes []string) (string, TokenInfo, error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "", TokenInfo{}, fmt.Errorf("token subject is required")
	}
	plain, err := GenerateToken()
	if err != nil {
		return "", TokenInfo{}, err
	}
	var idBuf [8]byte
	if _, err := rand.Read(idBuf[:]); err != nil {
		return "", TokenInfo{}, fmt.Errorf("generate token id: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.load()
	if err != nil {
		return "", TokenInfo{}, err
	}
	rec := storedToken{TokenInfo: TokenInfo{ID: hex.EncodeToString(idBuf[:]), Subject: subject, Scopes: copyScopes(scopes), CreatedAt: time.Now().UTC()}, Hash: hashToken(plain)}
	if err := s.save(append(tokens, rec)); err != nil {
		return "", TokenInfo{}, err
	}
	return plain, publicInfo(rec), nil
}

// List returns redacted token metadata.
func (s *TokenStore) List(_ context.Context) ([]TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]TokenInfo, 0, len(tokens))
	for _, rec := range tokens {
		out = append(out, publicInfo(rec))
	}
	return out, nil
}

func (s *TokenStore) mutate(id string, fn func([]storedToken) ([]storedToken, error)) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("token id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.load()
	if err != nil {
		return err
	}
	next, err := fn(tokens)
	if err != nil {
		return err
	}
	return s.save(next)
}

// Revoke marks a token unusable while retaining its metadata.
func (s *TokenStore) Revoke(_ context.Context, id string) error {
	return s.mutate(id, func(tokens []storedToken) ([]storedToken, error) {
		for i := range tokens {
			if tokens[i].ID == id {
				tokens[i].Revoked = true
				return tokens, nil
			}
		}
		return nil, gate.ErrNotFound
	})
}

// Delete removes a token record entirely.
func (s *TokenStore) Delete(_ context.Context, id string) error {
	return s.mutate(id, func(tokens []storedToken) ([]storedToken, error) {
		out := make([]storedToken, 0, len(tokens))
		for _, rec := range tokens {
			if rec.ID != id {
				out = append(out, rec)
			}
		}
		if len(out) == len(tokens) {
			return nil, gate.ErrNotFound
		}
		return out, nil
	})
}

// Name implements IdentitySource.
func (s *TokenStore) Name() string { return "local-tokens" }

// Verify implements IdentitySource using constant-time hash comparison.
func (s *TokenStore) Verify(_ context.Context, token string) (*Identity, error) {
	if token == "" {
		return nil, gate.ErrUnauthorized
	}
	want := []byte(hashToken(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.load()
	if err != nil {
		return nil, err
	}
	var matched *storedToken
	for i := range tokens {
		if subtle.ConstantTimeCompare([]byte(tokens[i].Hash), want) == 1 && !tokens[i].Revoked {
			rec := tokens[i]
			matched = &rec
		}
	}
	if matched == nil {
		return nil, gate.ErrUnauthorized
	}
	return &Identity{ID: matched.Subject, Source: "local", ExternalID: matched.Subject, Name: matched.Subject, Roles: copyScopes(matched.Scopes), ChannelType: "cli", ChannelConfig: map[string]string{}}, nil
}

func (s *Service) tokenStore() (*TokenStore, error) {
	if err := s.Open(); err != nil {
		return nil, err
	}
	if s.tokens == nil {
		return nil, fmt.Errorf("token store is unavailable")
	}
	return s.tokens, nil
}

// IssueToken issues a hashed local static token for subject.
func (s *Service) IssueToken(ctx context.Context, subject string, scopes []string) (string, TokenInfo, error) {
	store, err := s.tokenStore()
	if err != nil {
		return "", TokenInfo{}, err
	}
	return store.Issue(ctx, subject, scopes)
}

// ListTokens returns redacted local static token metadata.
func (s *Service) ListTokens(ctx context.Context) ([]TokenInfo, error) {
	store, err := s.tokenStore()
	if err != nil {
		return nil, err
	}
	return store.List(ctx)
}

// RevokeToken revokes a local static token by ID.
func (s *Service) RevokeToken(ctx context.Context, id string) error {
	store, err := s.tokenStore()
	if err != nil {
		return err
	}
	return store.Revoke(ctx, id)
}

// DeleteToken deletes a local static token by ID.
func (s *Service) DeleteToken(ctx context.Context, id string) error {
	store, err := s.tokenStore()
	if err != nil {
		return err
	}
	return store.Delete(ctx, id)
}
