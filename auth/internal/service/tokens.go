package service

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"time"
)

// IssueToken 为指定活跃用户签发新的静态令牌，数据库仅保存哈希值。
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

// VerifyToken 以常量时间比对哈希校验静态令牌并返回对应活跃用户。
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

// RevokeToken 吊销指定 ID 的静态令牌。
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

// ListTokens 列出指定用户拥有的全部静态令牌元数据。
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

// randomHex 生成指定字节数的加密安全随机十六进制字符串。
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	_, err := rand.Read(buf)
	return hex.EncodeToString(buf), err
}

// hashToken 计算明文令牌的 SHA-256 十六进制摘要。
func hashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}
