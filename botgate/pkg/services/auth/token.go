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
	"syscall"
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

type TokenStore struct {
	path string
	mu   sync.Mutex
}

func OpenTokenStore(path string) (*TokenStore, error) {
	s := &TokenStore{path: path}
	_, err := s.read()
	return s, err
}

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

func copyScopes(in []string) []string {
	return append([]string{}, in...)
}

func (s *TokenStore) read() ([]storedToken, error) {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Tokens []storedToken `json:"tokens"`
	}
	err = json.Unmarshal(raw, &file)
	return file.Tokens, err
}

func (s *TokenStore) write(tokens []storedToken) error {
	raw, err := json.MarshalIndent(struct {
		Tokens []storedToken `json:"tokens"`
	}{tokens}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".tokens-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	_ = tmp.Chmod(tokenFileMode)
	_, werr := tmp.Write(raw)
	_ = tmp.Close()
	if werr != nil {
		return werr
	}
	if err := os.Rename(name, s.path); err != nil {
		return err
	}
	return os.Chmod(s.path, tokenFileMode)
}

func (s *TokenStore) locked(fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, tokenFileMode)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func (s *TokenStore) Issue(_ context.Context, subject string, scopes []string) (string, TokenInfo, error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "", TokenInfo{}, fmt.Errorf("token subject is required")
	}
	plain, err := GenerateToken()
	var idBuf [8]byte
	if err == nil {
		_, err = rand.Read(idBuf[:])
	}
	if err != nil {
		return "", TokenInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var rec storedToken
	err = s.locked(func() error {
		tokens, err := s.read()
		if err != nil {
			return err
		}
		rec = storedToken{TokenInfo: TokenInfo{ID: hex.EncodeToString(idBuf[:]), Subject: subject, Scopes: copyScopes(scopes), CreatedAt: time.Now().UTC()}, Hash: hashToken(plain)}
		return s.write(append(tokens, rec))
	})
	return plain, TokenInfo{ID: rec.ID, Subject: rec.Subject, Scopes: copyScopes(rec.Scopes), CreatedAt: rec.CreatedAt, Revoked: rec.Revoked}, err
}

func (s *TokenStore) List(_ context.Context) ([]TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.read()
	out := make([]TokenInfo, 0, len(tokens))
	for _, rec := range tokens {
		out = append(out, TokenInfo{ID: rec.ID, Subject: rec.Subject, Scopes: copyScopes(rec.Scopes), CreatedAt: rec.CreatedAt, Revoked: rec.Revoked})
	}
	return out, err
}

func (s *TokenStore) mutate(id string, fn func([]storedToken) ([]storedToken, error)) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("token id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locked(func() error {
		tokens, err := s.read()
		if err != nil {
			return err
		}
		next, err := fn(tokens)
		if err != nil {
			return err
		}
		return s.write(next)
	})
}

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

func (s *TokenStore) Name() string { return "local-tokens" }

func (s *TokenStore) Verify(_ context.Context, token string) (*Identity, error) {
	want := []byte(hashToken(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.read()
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

func (s *Service) IssueToken(ctx context.Context, subject string, scopes []string) (string, TokenInfo, error) {
	if _, err := s.tokenStore(); err != nil {
		return "", TokenInfo{}, err
	}
	return s.tokens.Issue(ctx, subject, scopes)
}

func (s *Service) ListTokens(ctx context.Context) ([]TokenInfo, error) {
	if _, err := s.tokenStore(); err != nil {
		return nil, err
	}
	return s.tokens.List(ctx)
}

func (s *Service) RevokeToken(ctx context.Context, id string) error {
	if _, err := s.tokenStore(); err != nil {
		return err
	}
	return s.tokens.Revoke(ctx, id)
}
