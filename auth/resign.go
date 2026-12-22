package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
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

// Gateway exchanges a raw token for a signed request ticket.
// The signing key is injected by the caller.
type Gateway struct {
	svc *Service
	key []byte
}

// NewGateway binds an auth service to a caller-supplied HMAC-SHA256 signing key.
func NewGateway(svc *Service, signKey []byte) (*Gateway, error) {
	if svc == nil {
		return nil, fmt.Errorf("service is required")
	}
	if len(signKey) == 0 {
		return nil, fmt.Errorf("signing key is required")
	}
	return &Gateway{svc: svc, key: append([]byte(nil), signKey...)}, nil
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
func (g *Gateway) Exchange(rawToken string, req RequestContext) (SignedContext, error) {
	if err := g.ready(); err != nil {
		return SignedContext{}, err
	}
	if strings.TrimSpace(rawToken) == "" {
		return SignedContext{}, fmt.Errorf("token is required")
	}
	fp, err := Fingerprint(req)
	if err != nil {
		return SignedContext{}, err
	}
	user, err := g.svc.VerifyToken(rawToken)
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
	signed.Signature = g.sign(signed)
	return signed, nil
}

// Verify checks the ticket signature, recomputes the request fingerprint, and
// optionally requires roles. Ticket age is not used as an expiry condition.
func (g *Gateway) Verify(signed SignedContext, req RequestContext, requiredRoles ...string) error {
	if err := g.ready(); err != nil {
		return err
	}
	got, err := hex.DecodeString(signed.Signature)
	if err != nil || len(got) != sha256.Size {
		return fmt.Errorf("invalid signature")
	}
	want, err := hex.DecodeString(g.sign(signed))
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

func (g *Gateway) ready() error {
	if g == nil || g.svc == nil || len(g.key) == 0 {
		return fmt.Errorf("gateway is not configured")
	}
	return nil
}

func (g *Gateway) sign(signed SignedContext) string {
	mac := hmac.New(sha256.New, g.key)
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
