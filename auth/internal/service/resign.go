package service

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"
)

// RequestContext is the immutable request snapshot used to compute a fingerprint.
type RequestContext struct {
	Action      string
	Target      string
	Params      map[string]string
	RequestedAt time.Time
}

// DefaultSignedContextTTL is the lifetime of a gateway-issued signed context ticket.
const DefaultSignedContextTTL = 5 * time.Minute

// SignedContextPrefix marks serialized gateway-issued HMAC signed context tickets
// so execution plugins can distinguish them from opaque bearer tokens even when
// forwarded under runner secret key "token".
const SignedContextPrefix = "hbsc1:"

// IsSignedContext reports whether raw carries the gateway signed-context prefix.
func IsSignedContext(raw string) bool {
	return strings.HasPrefix(raw, SignedContextPrefix)
}

var (
	ErrSigningKeyRequired   = errors.New("signing key is required")
	ErrInvalidSignedContext = errors.New("invalid signed context")
	ErrExpiredSignedContext = errors.New("signed context expired")
)

// GatewaySignedContext is the short-lived immutable HMAC ticket issued by the
// gateway after authenticating a bearer token. It never carries the raw token.
type GatewaySignedContext struct {
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	Roles     []string  `json:"roles"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expires_at"`
	Signature string    `json:"signature"`
}

// SignedContext is the gateway ticket issued after stripping the raw token.
// It never contains the original token.
type SignedContext struct {
	UserID      string    `json:"user_id"`
	Roles       []string  `json:"roles"`
	RequestedAt time.Time `json:"requested_at"`
	Fingerprint string    `json:"fingerprint"`
	IssuedAt    time.Time `json:"issued_at"`
	Signature   string    `json:"signature"`
}

// Fingerprint returns a deterministic SHA-256 digest of the canonical request
// and RequestedAt.UTC().UnixNano(). The same request always yields the same digest.
func Fingerprint(req RequestContext) (string, error) {
	payload, err := canonicalRequest(req)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

// Exchange authenticates rawToken and returns a signed ticket bound to the
// request fingerprint. The returned ticket does not include the raw token.
func (s *Service) Exchange(rawToken string, req RequestContext) (SignedContext, error) {
	if err := s.signingReady(); err != nil {
		return SignedContext{}, err
	}
	if strings.TrimSpace(rawToken) == "" {
		return SignedContext{}, fmt.Errorf("token is required")
	}
	fp, err := Fingerprint(req)
	if err != nil {
		return SignedContext{}, err
	}
	user, err := s.VerifyToken(rawToken)
	if err != nil {
		return SignedContext{}, err
	}
	signed := SignedContext{
		UserID:      user.ID,
		Roles:       append([]string{}, user.Roles...),
		RequestedAt: req.RequestedAt.UTC(),
		Fingerprint: fp,
		IssuedAt:    time.Now().UTC(),
	}
	signed.Signature = s.sign(signed)
	return signed, nil
}

// Verify checks the ticket signature, recomputes the request fingerprint, and
// optionally requires roles. Ticket age is not used as an expiry condition.
func (s *Service) Verify(signed SignedContext, req RequestContext, requiredRoles ...string) error {
	if err := s.signingReady(); err != nil {
		return err
	}
	got, err := hex.DecodeString(signed.Signature)
	if err != nil || len(got) != sha256.Size {
		return fmt.Errorf("invalid signature")
	}
	want, err := hex.DecodeString(s.sign(signed))
	if err != nil || !hmac.Equal(got, want) {
		return fmt.Errorf("invalid signature")
	}
	fp, err := Fingerprint(req)
	if err != nil {
		return err
	}
	if !hmac.Equal([]byte(signed.Fingerprint), []byte(fp)) {
		return fmt.Errorf("fingerprint mismatch")
	}
	if !signed.RequestedAt.UTC().Equal(req.RequestedAt.UTC()) {
		return fmt.Errorf("requested_at mismatch")
	}
	for _, role := range requiredRoles {
		if role = strings.TrimSpace(role); role == "" {
			return fmt.Errorf("required role must not be empty")
		}
		if !slices.Contains(signed.Roles, role) {
			return fmt.Errorf("missing required role")
		}
	}
	return nil
}

// VerifyExecutionToken validates a static token or, when oauthEnabled is true,
// an OAuth access token bound to oauthPublicURL. Service.VerifyToken remains
// strictly limited to static tokens.
func (s *Service) VerifyExecutionToken(plain, oauthPublicURL string, oauthEnabled bool) (*User, error) {
	user, err := s.VerifyToken(plain)
	if err == nil {
		return user, nil
	}
	if oauthEnabled {
		if oauthUser, oErr := s.VerifyOAuthAccessToken(plain, oauthPublicURL); oErr == nil && oauthUser != nil {
			return oauthUser, nil
		}
	}
	return nil, err
}

// IssueSignedContext signs a short-lived immutable identity context for user.
func (s *Service) IssueSignedContext(user *User, ttl time.Duration) (string, error) {
	if err := s.signingReady(); err != nil {
		return "", err
	}
	if user == nil || strings.TrimSpace(user.ID) == "" || user.Status != StatusActive {
		return "", fmt.Errorf("unauthorized")
	}
	if ttl <= 0 {
		ttl = DefaultSignedContextTTL
	}
	sc := GatewaySignedContext{
		UserID:    user.ID,
		Username:  user.Name,
		Roles:     append([]string{}, user.Roles...),
		Status:    user.Status,
		ExpiresAt: s.oauthNowTime().UTC().Add(ttl),
	}
	sc.Signature = s.signGatewayContext(sc)
	raw, err := json.Marshal(sc)
	if err != nil {
		return "", err
	}
	return SignedContextPrefix + string(raw), nil
}

// ExchangeSignedContext authenticates rawToken on the execution plane and returns
// a short-lived HMAC-signed identity context JSON string without the raw token.
func (s *Service) ExchangeSignedContext(rawToken, oauthPublicURL string, oauthEnabled bool, ttl time.Duration) (string, error) {
	if err := s.signingReady(); err != nil {
		return "", err
	}
	if strings.TrimSpace(rawToken) == "" {
		return "", fmt.Errorf("token is required")
	}
	user, err := s.VerifyExecutionToken(rawToken, oauthPublicURL, oauthEnabled)
	if err != nil {
		return "", err
	}
	return s.IssueSignedContext(user, ttl)
}

// VerifySignedContext validates signature, active status, and expiration at the current time.
func (s *Service) VerifySignedContext(raw string) (*User, error) {
	return s.VerifySignedContextAt(raw, s.oauthNowTime())
}

// VerifySignedContextAt validates signature, active status, and expiration at now.
func (s *Service) VerifySignedContextAt(raw string, now time.Time) (*User, error) {
	return s.verifyGatewaySignedContext(raw, now, true, "")
}

// VerifySignedContextForRun validates a signed context for a previously admitted
// durable run resuming after suspension. It verifies signing key, strict JSON shape,
// HMAC signature, active status, and actor binding without rejecting admission TTL expiry.
func (s *Service) VerifySignedContextForRun(raw, expectedActorID string) (*User, error) {
	if strings.TrimSpace(expectedActorID) == "" {
		return nil, ErrInvalidSignedContext
	}
	return s.verifyGatewaySignedContext(raw, s.oauthNowTime(), false, expectedActorID)
}

func (s *Service) verifyGatewaySignedContext(raw string, now time.Time, checkExpiry bool, expectedActorID string) (*User, error) {
	if err := s.signingReady(); err != nil {
		return nil, err
	}
	payload, ok := strings.CutPrefix(raw, SignedContextPrefix)
	if !ok {
		return nil, ErrInvalidSignedContext
	}
	var sc GatewaySignedContext
	dec := json.NewDecoder(strings.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sc); err != nil {
		return nil, ErrInvalidSignedContext
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, ErrInvalidSignedContext
	}
	if strings.TrimSpace(sc.UserID) == "" || sc.ExpiresAt.IsZero() {
		return nil, ErrInvalidSignedContext
	}
	got, err := hex.DecodeString(sc.Signature)
	if err != nil || len(got) != sha256.Size {
		return nil, ErrInvalidSignedContext
	}
	want, err := hex.DecodeString(s.signGatewayContext(sc))
	if err != nil || !hmac.Equal(got, want) {
		return nil, ErrInvalidSignedContext
	}
	if sc.Status != StatusActive {
		return nil, ErrInvalidSignedContext
	}
	if expectedActorID != "" && sc.UserID != expectedActorID {
		return nil, ErrInvalidSignedContext
	}
	if checkExpiry && !now.UTC().Before(sc.ExpiresAt.UTC()) {
		return nil, ErrExpiredSignedContext
	}
	return &User{
		ID:     sc.UserID,
		Name:   sc.Username,
		Status: sc.Status,
		Roles:  append([]string{}, sc.Roles...),
	}, nil
}

func (s *Service) signGatewayContext(sc GatewaySignedContext) string {
	mac := hmac.New(sha256.New, s.signKey)
	_, _ = mac.Write(canonicalGatewayContext(sc))
	return hex.EncodeToString(mac.Sum(nil))
}

func canonicalGatewayContext(sc GatewaySignedContext) []byte {
	var buf bytes.Buffer
	writeString(&buf, "hbots.signed_context.v1")
	writeString(&buf, sc.UserID)
	writeString(&buf, sc.Username)
	writeString(&buf, sc.Status)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(sc.Roles)))
	for _, role := range sc.Roles {
		writeString(&buf, role)
	}
	_ = binary.Write(&buf, binary.BigEndian, sc.ExpiresAt.UTC().UnixNano())
	return buf.Bytes()
}

func (s *Service) signingReady() error {
	if s == nil || len(s.signKey) == 0 {
		return ErrSigningKeyRequired
	}
	return nil
}

func (s *Service) sign(signed SignedContext) string {
	mac := hmac.New(sha256.New, s.signKey)
	_, _ = mac.Write(canonicalTicket(signed))
	return hex.EncodeToString(mac.Sum(nil))
}

func canonicalRequest(req RequestContext) ([]byte, error) {
	action := strings.TrimSpace(req.Action)
	if action == "" {
		return nil, fmt.Errorf("action is required")
	}
	if req.RequestedAt.IsZero() {
		return nil, fmt.Errorf("requested_at is required")
	}
	var buf bytes.Buffer
	writeString(&buf, action)
	writeString(&buf, req.Target)
	keys := make([]string, 0, len(req.Params))
	for key := range req.Params {
		if strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("param key must not be empty")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(keys)))
	for _, key := range keys {
		writeString(&buf, key)
		writeString(&buf, req.Params[key])
	}
	_ = binary.Write(&buf, binary.BigEndian, req.RequestedAt.UTC().UnixNano())
	return buf.Bytes(), nil
}

func canonicalTicket(signed SignedContext) []byte {
	var buf bytes.Buffer
	writeString(&buf, signed.UserID)
	roles := append([]string{}, signed.Roles...)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(roles)))
	for _, role := range roles {
		writeString(&buf, role)
	}
	_ = binary.Write(&buf, binary.BigEndian, signed.RequestedAt.UTC().UnixNano())
	writeString(&buf, signed.Fingerprint)
	_ = binary.Write(&buf, binary.BigEndian, signed.IssuedAt.UTC().UnixNano())
	return buf.Bytes()
}

func writeString(buf *bytes.Buffer, value string) {
	_ = binary.Write(buf, binary.BigEndian, uint32(len(value)))
	buf.WriteString(value)
}
