package service

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SignedContextPrefix marks internal HMAC-signed request contexts (no expiry/TTL).
const SignedContextPrefix = "hbsc1:"

const (
	// IssuerGateway 表示令牌由网关在校验外部凭据后签发。
	IssuerGateway = "gateway"
	// CapacityRequester 表示令牌以请求人身份签发。签名身份与用户角色相互独立。
	CapacityRequester = "requester"
)

// ErrUnauthorized indicates an invalid or unaccepted credential.
var ErrUnauthorized = errors.New("unauthorized")

// RequestContext is the immutable request snapshot used to compute a fingerprint.
type RequestContext struct {
	Action      string
	Target      string
	Params      map[string]string
	RequestedAt time.Time
}

// SignedContext 是去掉原始令牌后签发的内部票据，不含原始 token。
// Issuer 记录签发方，Capacity 记录签名身份；二者都参与 HMAC，且与 Roles 无关。
type SignedContext struct {
	UserID      string    `json:"user_id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Roles       []string  `json:"roles"`
	Issuer      string    `json:"issuer"`
	Capacity    string    `json:"capacity"`
	RequestedAt time.Time `json:"requested_at"`
	Fingerprint string    `json:"fingerprint"`
	IssuedAt    time.Time `json:"issued_at"`
	Signature   string    `json:"signature"`
}

// IsSignedContext reports whether token carries the internal hbsc1: prefix.
func IsSignedContext(token string) bool {
	return strings.HasPrefix(strings.TrimSpace(token), SignedContextPrefix)
}

// EncodeSignedContext serializes a SignedContext as hbsc1:<base64url>.
func EncodeSignedContext(signed SignedContext) (string, error) {
	if strings.TrimSpace(signed.UserID) == "" || strings.TrimSpace(signed.Signature) == "" ||
		strings.TrimSpace(signed.Issuer) == "" || strings.TrimSpace(signed.Capacity) == "" {
		return "", fmt.Errorf("signed context is incomplete")
	}
	raw, err := json.Marshal(signed)
	if err != nil {
		return "", err
	}
	return SignedContextPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeSignedContext parses an hbsc1:<base64url> string into a SignedContext.
func DecodeSignedContext(token string) (SignedContext, error) {
	body, ok := strings.CutPrefix(strings.TrimSpace(token), SignedContextPrefix)
	if !ok || body == "" {
		return SignedContext{}, ErrUnauthorized
	}
	var signed SignedContext
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || json.Unmarshal(raw, &signed) != nil {
		return SignedContext{}, ErrUnauthorized
	}
	return signed, nil
}

// CanonicalInputParams normalizes inputs so nil/{} and JSON/Starlark numeric round-trips match
// without losing integer precision through float64.
func CanonicalInputParams(inputs map[string]any) (map[string]string, error) {
	if len(inputs) == 0 {
		return map[string]string{"inputs": "{}"}, nil
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	var norm any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&norm); err != nil {
		return nil, err
	}
	norm, err = canonicalizeJSONValue(norm)
	if err != nil {
		return nil, err
	}
	canon, err := json.Marshal(norm)
	return map[string]string{"inputs": string(canon)}, err
}

func canonicalizeJSONValue(v any) (any, error) {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			norm, err := canonicalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			val[k] = norm
		}
		return val, nil
	case []any:
		for i, item := range val {
			norm, err := canonicalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			val[i] = norm
		}
		return val, nil
	case json.Number:
		return normalizeJSONNumber(val)
	default:
		return val, nil
	}
}

func normalizeJSONNumber(n json.Number) (json.Number, error) {
	s := strings.TrimSpace(n.String())
	if s == "" {
		return "", fmt.Errorf("empty json number")
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	mantissa, expStr, hasExp := s, "", false
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mantissa = s[:idx]
		expStr = s[idx+1:]
		hasExp = true
	}
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if intPart == "" || !allASCIIDigits(intPart) || (hasDot && (fracPart == "" || !allASCIIDigits(fracPart))) {
		return "", fmt.Errorf("invalid json number %q", n)
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return json.Number("0"), nil
	}
	var exp int64
	if hasExp {
		var err error
		exp, err = strconv.ParseInt(expStr, 10, 64)
		if err != nil {
			return "", fmt.Errorf("invalid json number exponent %q: %w", n, err)
		}
		const maxSafeExp = 1 << 60
		if exp > maxSafeExp || exp < -maxSafeExp {
			return "", fmt.Errorf("json number exponent out of range: %q", n)
		}
	}
	trimmed := strings.TrimRight(digits, "0")
	trailingZeros := int64(len(digits) - len(trimmed))
	digits = trimmed
	exp += trailingZeros - int64(len(fracPart))
	sciExp := exp + int64(len(digits)) - 1

	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	switch {
	case sciExp >= 21 || sciExp < -6:
		b.WriteByte(digits[0])
		if len(digits) > 1 {
			b.WriteByte('.')
			b.WriteString(digits[1:])
		}
		b.WriteByte('e')
		if sciExp >= 0 {
			b.WriteByte('+')
		}
		b.WriteString(strconv.FormatInt(sciExp, 10))
	case exp >= 0:
		b.WriteString(digits)
		b.WriteString(strings.Repeat("0", int(exp)))
	case sciExp >= 0:
		split := int(sciExp) + 1
		b.WriteString(digits[:split])
		b.WriteByte('.')
		b.WriteString(digits[split:])
	default:
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", int(-sciExp-1)))
		b.WriteString(digits)
	}
	return json.Number(b.String()), nil
}

func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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

// AuthenticateExternalToken validates a static or OAuth access token and rejects hbsc1:.
func (s *Service) AuthenticateExternalToken(plain, oauthPublicURL string) (*User, error) {
	if strings.TrimSpace(plain) == "" || IsSignedContext(plain) {
		return nil, ErrUnauthorized
	}
	if err := s.signingReady(); err != nil {
		return nil, err
	}
	if user, err := s.VerifyToken(plain); err == nil {
		return user, nil
	}
	if user, err := s.VerifyOAuthAccessToken(plain, oauthPublicURL); err == nil && user != nil {
		return user, nil
	}
	return nil, ErrUnauthorized
}

// SignContext 为已验证用户签发绑定请求指纹的票据。
// 网关路径固定写入 issuer=gateway、capacity=requester。
func (s *Service) SignContext(user User, req RequestContext) (SignedContext, error) {
	return s.issueSignedContext(user, req, IssuerGateway, CapacityRequester)
}

// issueSignedContext 按指定签发方与签名身份签发票据。空 issuer 或 capacity 会被拒绝。
func (s *Service) issueSignedContext(user User, req RequestContext, issuer, capacity string) (SignedContext, error) {
	if err := s.signingReady(); err != nil {
		return SignedContext{}, err
	}
	if strings.TrimSpace(user.ID) == "" || user.Status != StatusActive {
		return SignedContext{}, fmt.Errorf("active user is required")
	}
	issuer, capacity = strings.TrimSpace(issuer), strings.TrimSpace(capacity)
	if issuer == "" || capacity == "" {
		return SignedContext{}, fmt.Errorf("issuer and capacity are required")
	}
	fp, err := Fingerprint(req)
	if err != nil {
		return SignedContext{}, err
	}
	signed := SignedContext{
		UserID:      user.ID,
		Name:        user.Name,
		Status:      user.Status,
		Roles:       append([]string{}, user.Roles...),
		Issuer:      issuer,
		Capacity:    capacity,
		RequestedAt: req.RequestedAt.UTC(),
		Fingerprint: fp,
		IssuedAt:    time.Now().UTC(),
	}
	signed.Signature = s.sign(signed)
	return signed, nil
}

// Exchange authenticates rawToken and returns a signed ticket bound to the
// request fingerprint. The returned ticket does not include the raw token.
func (s *Service) Exchange(rawToken string, req RequestContext) (SignedContext, error) {
	if strings.TrimSpace(rawToken) == "" || IsSignedContext(rawToken) {
		return SignedContext{}, fmt.Errorf("token is required")
	}
	if err := s.signingReady(); err != nil {
		return SignedContext{}, err
	}
	user, err := s.VerifyToken(rawToken)
	if err != nil {
		return SignedContext{}, err
	}
	return s.SignContext(*user, req)
}

// SignPipelineContext 签发绑定流水线与入参的 hbsc1: 令牌。
// 网关现有签发路径写入 issuer=gateway、capacity=requester。
func (s *Service) SignPipelineContext(user User, pipeline string, inputs map[string]any) (string, error) {
	params, err := CanonicalInputParams(inputs)
	if err != nil {
		return "", err
	}
	signed, err := s.SignContext(user, RequestContext{Action: pipeline, Params: params, RequestedAt: time.Now().UTC()})
	if err != nil {
		return "", err
	}
	return EncodeSignedContext(signed)
}

// VerifyPipelineContext 按流水线与入参校验 hbsc1: 令牌。
// 未声明期望时默认要求 capacity=requester，不限制 issuer。
func (s *Service) VerifyPipelineContext(token, pipeline string, inputs map[string]any) (*User, error) {
	return s.VerifyPipelineContextExpect(token, pipeline, inputs, "", "")
}

// VerifyPipelineContextExpect 校验 hbsc1: 令牌，并核对期望的签名身份与可选签发方。
// capacity 为空时默认 requester；issuer 为空时不限制签发方。角色检查不能代替本检查。
func (s *Service) VerifyPipelineContextExpect(token, pipeline string, inputs map[string]any, issuer, capacity string) (*User, error) {
	signed, err := DecodeSignedContext(token)
	params, pErr := CanonicalInputParams(inputs)
	if err != nil || pErr != nil || s.Verify(signed, RequestContext{Action: pipeline, Params: params, RequestedAt: signed.RequestedAt}) != nil {
		return nil, ErrUnauthorized
	}
	if matchTicketExpect(signed, issuer, capacity) != nil {
		return nil, ErrUnauthorized
	}
	return &User{ID: signed.UserID, Name: signed.Name, Status: signed.Status, Roles: append([]string{}, signed.Roles...)}, nil
}

// matchTicketExpect 核对票据上的签名身份与可选签发方。capacity 为空时默认 requester。
// 升级前签发、且 issuer/capacity 皆空的旧票，按网关请求人票处理。
func matchTicketExpect(signed SignedContext, issuer, capacity string) error {
	gotIssuer, gotCapacity := signed.Issuer, signed.Capacity
	if isLegacyTicket(signed) {
		gotIssuer, gotCapacity = IssuerGateway, CapacityRequester
	}
	wantCapacity := strings.TrimSpace(capacity)
	if wantCapacity == "" {
		wantCapacity = CapacityRequester
	}
	if gotCapacity != wantCapacity {
		return fmt.Errorf("capacity mismatch")
	}
	if wantIssuer := strings.TrimSpace(issuer); wantIssuer != "" && gotIssuer != wantIssuer {
		return fmt.Errorf("issuer mismatch")
	}
	return nil
}

// isLegacyTicket 识别本变更前签发、尚未写入 issuer/capacity 的 hbsc1: 票据。
func isLegacyTicket(signed SignedContext) bool {
	return strings.TrimSpace(signed.Issuer) == "" && strings.TrimSpace(signed.Capacity) == ""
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
	legacy := isLegacyTicket(signed)
	wantHex := s.sign(signed)
	if legacy {
		wantHex = s.signLegacy(signed)
	} else if strings.TrimSpace(signed.Issuer) == "" || strings.TrimSpace(signed.Capacity) == "" {
		return fmt.Errorf("issuer and capacity are required")
	}
	want, err := hex.DecodeString(wantHex)
	if err != nil || !hmac.Equal(got, want) {
		return fmt.Errorf("invalid signature")
	}
	if strings.TrimSpace(signed.UserID) == "" || signed.Status != StatusActive {
		return fmt.Errorf("inactive user")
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

func (s *Service) signingReady() error {
	if s == nil || len(s.signKey) == 0 {
		return fmt.Errorf("signing key is required")
	}
	return nil
}

func (s *Service) sign(signed SignedContext) string {
	mac := hmac.New(sha256.New, s.signKey)
	_, _ = mac.Write(canonicalTicket(signed))
	return hex.EncodeToString(mac.Sum(nil))
}

// signLegacy 按升级前的字段集合计算 HMAC，仅用于校验旧票。
func (s *Service) signLegacy(signed SignedContext) string {
	mac := hmac.New(sha256.New, s.signKey)
	_, _ = mac.Write(canonicalTicketLegacy(signed))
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
	writeString(&buf, signed.Name)
	writeString(&buf, signed.Status)
	roles := append([]string{}, signed.Roles...)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(roles)))
	for _, role := range roles {
		writeString(&buf, role)
	}
	_ = binary.Write(&buf, binary.BigEndian, signed.RequestedAt.UTC().UnixNano())
	writeString(&buf, signed.Fingerprint)
	_ = binary.Write(&buf, binary.BigEndian, signed.IssuedAt.UTC().UnixNano())
	writeString(&buf, signed.Issuer)
	writeString(&buf, signed.Capacity)
	return buf.Bytes()
}

func canonicalTicketLegacy(signed SignedContext) []byte {
	var buf bytes.Buffer
	writeString(&buf, signed.UserID)
	writeString(&buf, signed.Name)
	writeString(&buf, signed.Status)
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
