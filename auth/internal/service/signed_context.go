package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// SignedContextPrefix marks internal HMAC-signed identity contexts (no expiry/TTL).
const SignedContextPrefix = "hbsc1:"

// ErrUnauthorized indicates an invalid or unaccepted credential.
var ErrUnauthorized = errors.New("unauthorized")

type signedIdentityPayload struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Status string   `json:"status"`
	Roles  []string `json:"roles"`
}

// IsSignedContext reports whether token carries the internal hbsc1: prefix.
func IsSignedContext(token string) bool {
	return strings.HasPrefix(strings.TrimSpace(token), SignedContextPrefix)
}

// IssueSignedContext signs an immutable identity snapshot without the raw token or TTL.
func (s *Service) IssueSignedContext(user *User) (string, error) {
	if err := s.signingReady(); err != nil {
		return "", err
	}
	if user == nil || strings.TrimSpace(user.ID) == "" || user.Status != StatusActive {
		return "", fmt.Errorf("active user is required")
	}
	raw, err := json.Marshal(signedIdentityPayload{ID: user.ID, Name: user.Name, Status: user.Status, Roles: append([]string{}, user.Roles...)})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	return SignedContextPrefix + body + "." + base64.RawURLEncoding.EncodeToString(s.hmacSum(SignedContextPrefix+body)), nil
}

// VerifySignedContext validates an hbsc1: context using HMAC-SHA256 without TTL checks.
func (s *Service) VerifySignedContext(token string) (*User, error) {
	if err := s.signingReady(); err != nil {
		return nil, err
	}
	rest, ok := strings.CutPrefix(token, SignedContextPrefix)
	body, sigB64, sep := strings.Cut(rest, ".")
	if !ok || !sep || body == "" || sigB64 == "" || strings.Contains(sigB64, ".") {
		return nil, ErrUnauthorized
	}
	gotSig, err := base64.RawURLEncoding.Strict().DecodeString(sigB64)
	if err != nil || len(gotSig) != sha256.Size || !hmac.Equal(gotSig, s.hmacSum(SignedContextPrefix+body)) {
		return nil, ErrUnauthorized
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	var p signedIdentityPayload
	if err != nil || json.Unmarshal(raw, &p) != nil || strings.TrimSpace(p.ID) == "" || p.Status != StatusActive {
		return nil, ErrUnauthorized
	}
	return &User{ID: p.ID, Name: p.Name, Status: p.Status, Roles: append([]string{}, p.Roles...)}, nil
}

// ExchangeExternalToken validates a static or OAuth token and issues an hbsc1: context.
func (s *Service) ExchangeExternalToken(plain, oauthPublicURL string) (string, error) {
	if strings.TrimSpace(plain) == "" || IsSignedContext(plain) {
		return "", ErrUnauthorized
	}
	if err := s.signingReady(); err != nil {
		return "", err
	}
	user, err := s.VerifyToken(plain)
	if err != nil {
		if user, err = s.VerifyOAuthAccessToken(plain, oauthPublicURL); err != nil || user == nil {
			return "", ErrUnauthorized
		}
	}
	return s.IssueSignedContext(user)
}

func (s *Service) hmacSum(data string) []byte {
	mac := hmac.New(sha256.New, s.signKey)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}
