package service

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"time"
)

func (s *Service) IssueToken(userID string) (string, TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return "", TokenInfo{}, err
	}
	i := s.userIndex(userID)
	if i < 0 || s.state.Users[i].Status != StatusActive {
		return "", TokenInfo{}, fmt.Errorf("user unavailable")
	}
	plain, err := randomHex(32)
	id, idErr := randomHex(8)
	if err != nil || idErr != nil {
		return "", TokenInfo{}, fmt.Errorf("generate token")
	}
	rec := storedToken{TokenInfo: TokenInfo{ID: id, UserID: userID, CreatedAt: time.Now().UTC()}, Hash: hashToken(plain)}
	return plain, rec.TokenInfo, s.commitLocked(func() { s.state.Tokens = append(s.state.Tokens, rec) })
}

func (s *Service) VerifyToken(plain string) (*User, error) {
	want := []byte(hashToken(plain))
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	for _, rec := range s.state.Tokens {
		if rec.Revoked || subtle.ConstantTimeCompare([]byte(rec.Hash), want) != 1 {
			continue
		}
		i := s.userIndex(rec.UserID)
		if i < 0 || s.state.Users[i].Status != StatusActive {
			return nil, fmt.Errorf("unauthorized")
		}
		out := cloneUser(s.state.Users[i])
		return &out, nil
	}
	return nil, fmt.Errorf("unauthorized")
}

func (s *Service) RevokeToken(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return err
	}
	for i := range s.state.Tokens {
		if s.state.Tokens[i].ID == id {
			return s.commitLocked(func() { s.state.Tokens[i].Revoked = true })
		}
	}
	return fmt.Errorf("token not found")
}

func (s *Service) ListTokens(userID string) ([]TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	if s.userIndex(userID) < 0 {
		return nil, fmt.Errorf("user not found")
	}
	out := make([]TokenInfo, 0)
	for _, rec := range s.state.Tokens {
		if rec.UserID == userID {
			out = append(out, rec.TokenInfo)
		}
	}
	return out, nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	_, err := rand.Read(buf)
	return hex.EncodeToString(buf), err
}

func hashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}
