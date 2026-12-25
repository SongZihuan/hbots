package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/auth"
)

const (
	// TokenPath is the RFC 6749 OAuth 2.1 token endpoint path.
	TokenPath = "/oauth/token"
	// RevokePath is the RFC 7009 OAuth token revocation endpoint path.
	RevokePath = "/oauth/revoke"
	// DefaultAccessTokenTTL is the lifetime of issued OAuth access tokens.
	DefaultAccessTokenTTL = time.Hour
	// DefaultRefreshTokenTTL is the lifetime of issued OAuth refresh tokens.
	DefaultRefreshTokenTTL = 30 * 24 * time.Hour
	maxTokenBodyBytes      = 16 << 10
)

var (
	ErrInvalidGrant  = errors.New("oauth invalid grant")
	ErrInvalidTarget = errors.New("oauth invalid target")
	ErrInvalidToken  = errors.New("oauth invalid token")
)

// TokenResponse is the RFC 6749 JSON response returned by POST /oauth/token.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// AccessTokenRecord stores non-secret metadata for an active OAuth access token.
type AccessTokenRecord struct {
	FamilyID  string
	ClientID  string
	UserID    string
	Resource  string
	Scope     string
	ExpiresAt time.Time
}

func randomHexBytes(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func tokenHash(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func isValidCodeVerifier(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		isAlphaNum := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '-' && b != '.' && b != '_' && b != '~' {
			return false
		}
	}
	return true
}

func verifyPKCES256(verifier, challenge string) bool {
	if !isValidCodeVerifier(verifier) || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

func lookupActiveNonAdmin(authSvc *auth.Service, userID string) (*auth.Identity, error) {
	if authSvc == nil || userID == "" {
		return nil, ErrInvalidGrant
	}
	users, err := authSvc.ListUsers()
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		if u.ID != userID {
			continue
		}
		if u.Status != "active" || slices.Contains(u.Roles, "admin") {
			return nil, ErrInvalidGrant
		}
		return &auth.Identity{ID: u.ID, Name: u.Name, Status: u.Status, Roles: u.Roles}, nil
	}
	return nil, ErrInvalidGrant
}

func isValidAccessTokenResource(resource, publicURL string) bool {
	if p := strings.TrimRight(strings.TrimSpace(publicURL), "/"); p != "" {
		return resource == p+"/mcp"
	}
	if resource == "" || strings.Contains(resource, "#") {
		return false
	}
	u, err := url.Parse(resource)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return u.Path == "/mcp" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.RawFragment == ""
}

func insertTokenPairTx(ctx context.Context, conn *sql.Conn, familyID, clientID, userID, resource, scope string, now time.Time) (TokenResponse, error) {
	if scope == "" {
		scope = "mcp"
	}
	accessToken, err := randomHexBytes(32)
	if err != nil {
		return TokenResponse{}, err
	}
	refreshToken, err := randomHexBytes(32)
	if err != nil {
		return TokenResponse{}, err
	}
	nowUnix := now.Unix()
	accessExp := now.Add(DefaultAccessTokenTTL).Unix()
	refreshExp := now.Add(DefaultRefreshTokenTTL).Unix()
	if _, err := conn.ExecContext(ctx, `INSERT INTO oauth_access_tokens (token_hash, family_id, client_id, user_id, resource, scope, expires_at, revoked_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?)`,
		tokenHash(accessToken), familyID, clientID, userID, resource, scope, accessExp, nowUnix); err != nil {
		return TokenResponse{}, err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO oauth_refresh_tokens (token_hash, family_id, client_id, user_id, resource, scope, expires_at, rotated_at, revoked_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?)`,
		tokenHash(refreshToken), familyID, clientID, userID, resource, scope, refreshExp, nowUnix); err != nil {
		return TokenResponse{}, err
	}
	return TokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    int64(DefaultAccessTokenTTL / time.Second),
		RefreshToken: refreshToken,
		Scope:        scope,
	}, nil
}

func revokeFamilyTx(ctx context.Context, conn *sql.Conn, familyID string, nowUnix int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE oauth_refresh_tokens SET revoked_at = ? WHERE family_id = ? AND (revoked_at IS NULL OR revoked_at = 0)`, nowUnix, familyID); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, `UPDATE oauth_access_tokens SET revoked_at = ? WHERE family_id = ? AND (revoked_at IS NULL OR revoked_at = 0)`, nowUnix, familyID)
	return err
}

func (s *ClientStore) issueTokenPair(clientID, userID, resource, scope, codeHash string) (TokenResponse, string, error) {
	if clientID == "" || userID == "" || resource == "" {
		return TokenResponse{}, "", errors.New("令牌参数不完整")
	}
	familyID, err := randomHexBytes(16)
	if err != nil {
		return TokenResponse{}, "", err
	}
	now := s.nowTime()
	var resp TokenResponse
	err = s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		if codeHash != "" {
			res, uErr := conn.ExecContext(ctx, `UPDATE oauth_auth_codes SET family_id = ? WHERE code_hash = ? AND consumed_at IS NOT NULL AND (family_id IS NULL OR family_id = '')`, familyID, codeHash)
			if uErr != nil {
				return uErr
			}
			rows, rErr := res.RowsAffected()
			if rErr != nil {
				return rErr
			}
			if rows != 1 {
				return ErrInvalidAuthCode
			}
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM oauth_access_tokens WHERE expires_at <= ?`, now.Unix()); err != nil {
			return err
		}
		var insErr error
		resp, insErr = insertTokenPairTx(ctx, conn, familyID, clientID, userID, resource, scope, now)
		return insErr
	})
	if err != nil {
		return TokenResponse{}, "", err
	}
	return resp, familyID, nil
}

// ExchangeAuthCode reads and validates an authorization code without consuming it, then
// atomically consumes the code, inserts the token pair, and links family_id in a single
// BEGIN IMMEDIATE transaction. Replaying a consumed code commits family-wide revocation
// (or writes a replay sentinel when unlinked) and returns ErrInvalidAuthCode.
func (s *ClientStore) ExchangeAuthCode(code string, validate func(AuthCode) (string, error)) (TokenResponse, string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return TokenResponse{}, "", ErrInvalidAuthCode
	}
	hash := authCodeHash(code)
	nowUnix := s.nowTime().Unix()

	var ac AuthCode
	var exp int64
	var consumedAt sql.NullInt64
	qErr := s.db.QueryRow(`SELECT client_id, user_id, redirect_uri, code_challenge, code_challenge_method, resource, scope, expires_at, consumed_at FROM oauth_auth_codes WHERE code_hash = ?`, hash).
		Scan(&ac.ClientID, &ac.UserID, &ac.RedirectURI, &ac.CodeChallenge, &ac.CodeChallengeMethod, &ac.Resource, &ac.Scope, &exp, &consumedAt)
	if errors.Is(qErr, sql.ErrNoRows) {
		return TokenResponse{}, "", ErrInvalidAuthCode
	}
	if qErr != nil {
		return TokenResponse{}, "", qErr
	}
	if consumedAt.Valid && consumedAt.Int64 != 0 {
		if rErr := s.handleAuthCodeReplay(hash); rErr != nil {
			return TokenResponse{}, "", rErr
		}
		return TokenResponse{}, "", ErrInvalidAuthCode
	}
	if exp <= nowUnix {
		return TokenResponse{}, "", ErrInvalidAuthCode
	}
	ac.ExpiresAt = time.Unix(exp, 0).UTC()

	resource := ac.Resource
	if validate != nil {
		var vErr error
		resource, vErr = validate(ac)
		if vErr != nil {
			return TokenResponse{}, "", vErr
		}
	}
	if ac.ClientID == "" || ac.UserID == "" || resource == "" {
		return TokenResponse{}, "", errors.New("令牌参数不完整")
	}

	familyID, err := randomHexBytes(16)
	if err != nil {
		return TokenResponse{}, "", err
	}
	var resp TokenResponse
	var outcomeErr error
	err = s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		txNow := s.nowTime()
		txNowUnix := txNow.Unix()
		res, uErr := conn.ExecContext(ctx, `UPDATE oauth_auth_codes SET consumed_at = ?, family_id = ? WHERE code_hash = ? AND consumed_at IS NULL AND expires_at > ?`,
			txNowUnix, familyID, hash, txNowUnix)
		if uErr != nil {
			return uErr
		}
		rows, rErr := res.RowsAffected()
		if rErr != nil {
			return rErr
		}
		if rows != 1 {
			if hErr := handleAuthCodeReplayTx(ctx, conn, hash, txNowUnix); hErr != nil {
				return hErr
			}
			// Return nil so withImmediateTx commits any family revocation or replay sentinel instead of rolling it back.
			outcomeErr = ErrInvalidAuthCode
			return nil
		}
		if _, dErr := conn.ExecContext(ctx, `DELETE FROM oauth_access_tokens WHERE expires_at <= ?`, txNowUnix); dErr != nil {
			return dErr
		}
		var insErr error
		resp, insErr = insertTokenPairTx(ctx, conn, familyID, ac.ClientID, ac.UserID, resource, ac.Scope, txNow)
		if insErr != nil {
			return insErr
		}
		if s.beforeExchangeCommitHook != nil {
			s.beforeExchangeCommitHook()
		}
		return nil
	})
	if err != nil {
		return TokenResponse{}, "", err
	}
	if outcomeErr != nil {
		return TokenResponse{}, "", outcomeErr
	}
	return resp, familyID, nil
}

// IssueTokenPair persists SHA-256 hashes of a new access/refresh token pair sharing a family_id.
func (s *ClientStore) IssueTokenPair(clientID, userID, resource, scope string) (TokenResponse, error) {
	resp, _, err := s.issueTokenPair(clientID, userID, resource, scope, "")
	return resp, err
}

// IssueTokenPairForAuthCode persists a new access/refresh token pair and links its family_id
// to the consumed authorization code row atomically, returning the token response and family_id.
func (s *ClientStore) IssueTokenPairForAuthCode(code, clientID, userID, resource, scope string) (TokenResponse, string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return TokenResponse{}, "", ErrInvalidAuthCode
	}
	return s.issueTokenPair(clientID, userID, resource, scope, authCodeHash(code))
}

// RotateRefreshToken atomically rotates a refresh token within its family.
// Reusing a rotated or revoked refresh token commits family-wide revocation before returning ErrInvalidGrant.
func (s *ClientStore) RotateRefreshToken(refreshToken, clientID string, hasClientID bool, reqResource, expectedResource, publicURL string, checkUser func(userID string) error) (TokenResponse, error) {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return TokenResponse{}, ErrInvalidGrant
	}
	hash := tokenHash(refreshToken)
	now := s.nowTime()
	nowUnix := now.Unix()
	var resp TokenResponse
	var outcomeErr error
	err := s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		var familyID, recClientID, userID, resource, scope string
		var expiresAt int64
		var rotatedAt, revokedAt sql.NullInt64
		qErr := conn.QueryRowContext(ctx, `SELECT family_id, client_id, user_id, resource, scope, expires_at, rotated_at, revoked_at FROM oauth_refresh_tokens WHERE token_hash = ?`, hash).
			Scan(&familyID, &recClientID, &userID, &resource, &scope, &expiresAt, &rotatedAt, &revokedAt)
		if errors.Is(qErr, sql.ErrNoRows) {
			return ErrInvalidGrant
		}
		if qErr != nil {
			return qErr
		}
		if (rotatedAt.Valid && rotatedAt.Int64 != 0) || (revokedAt.Valid && revokedAt.Int64 != 0) {
			if rErr := revokeFamilyTx(ctx, conn, familyID, nowUnix); rErr != nil {
				return rErr
			}
			// Return nil so withImmediateTx commits the family revocation instead of rolling it back.
			outcomeErr = ErrInvalidGrant
			return nil
		}
		if expiresAt <= nowUnix {
			return ErrInvalidGrant
		}
		if hasClientID && clientID != recClientID {
			return ErrInvalidGrant
		}
		if reqResource != "" && (reqResource != resource || reqResource != expectedResource) {
			return ErrInvalidTarget
		}
		if !isValidAccessTokenResource(resource, publicURL) {
			return ErrInvalidGrant
		}
		if checkUser != nil {
			if uErr := checkUser(userID); uErr != nil {
				return uErr
			}
		}
		if _, uErr := conn.ExecContext(ctx, `UPDATE oauth_refresh_tokens SET rotated_at = ? WHERE token_hash = ?`, nowUnix, hash); uErr != nil {
			return uErr
		}
		var insErr error
		resp, insErr = insertTokenPairTx(ctx, conn, familyID, recClientID, userID, resource, scope, now)
		return insErr
	})
	if err != nil {
		return TokenResponse{}, err
	}
	if outcomeErr != nil {
		return TokenResponse{}, outcomeErr
	}
	return resp, nil
}

// RevokeToken revokes an access token or the entire token family of a refresh token.
// Unknown tokens are treated as no-ops per RFC 7009.
func (s *ClientStore) RevokeToken(token, hint string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	hash := tokenHash(token)
	nowUnix := s.nowTime().Unix()
	return s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		tryAccess := func() (bool, error) {
			var found int
			err := conn.QueryRowContext(ctx, `SELECT 1 FROM oauth_access_tokens WHERE token_hash = ?`, hash).Scan(&found)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE oauth_access_tokens SET revoked_at = ? WHERE token_hash = ? AND (revoked_at IS NULL OR revoked_at = 0)`, nowUnix, hash); err != nil {
				return false, err
			}
			return true, nil
		}
		tryRefresh := func() (bool, error) {
			var familyID string
			err := conn.QueryRowContext(ctx, `SELECT family_id FROM oauth_refresh_tokens WHERE token_hash = ?`, hash).Scan(&familyID)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if err := revokeFamilyTx(ctx, conn, familyID, nowUnix); err != nil {
				return false, err
			}
			return true, nil
		}
		first, second := tryAccess, tryRefresh
		if hint == "refresh_token" {
			first, second = tryRefresh, tryAccess
		}
		matched, err := first()
		if err != nil || matched {
			return err
		}
		_, err = second()
		return err
	})
}

// LookupAccessToken returns metadata for an active, unrevoked access token.
func (s *ClientStore) LookupAccessToken(token string) (AccessTokenRecord, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return AccessTokenRecord{}, ErrInvalidToken
	}
	var rec AccessTokenRecord
	var exp int64
	err := s.db.QueryRow(`SELECT family_id, client_id, user_id, resource, scope, expires_at FROM oauth_access_tokens WHERE token_hash = ? AND (revoked_at IS NULL OR revoked_at = 0) AND expires_at > ?`,
		tokenHash(token), s.nowTime().Unix()).Scan(&rec.FamilyID, &rec.ClientID, &rec.UserID, &rec.Resource, &rec.Scope, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return AccessTokenRecord{}, ErrInvalidToken
	}
	if err != nil {
		return AccessTokenRecord{}, err
	}
	rec.ExpiresAt = time.Unix(exp, 0).UTC()
	return rec, nil
}

// AccessTokenVerifier validates OAuth access tokens for the execution plane (/mcp, /v1/command, /v1/query).
type AccessTokenVerifier struct {
	mu        sync.RWMutex
	store     *ClientStore
	auth      *auth.Service
	publicURL string
}

// NewAccessTokenVerifier creates a verifier enforcing the configured publicURL audience when set.
func NewAccessTokenVerifier(publicURL string) *AccessTokenVerifier {
	return &AccessTokenVerifier{publicURL: strings.TrimSpace(publicURL)}
}

// Bind attaches or detaches the backing ClientStore and auth.Service.
func (v *AccessTokenVerifier) Bind(store *ClientStore, authSvc *auth.Service) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.store = store
	v.auth = authSvc
}

// Verify checks token validity, audience binding, and current user status/roles.
func (v *AccessTokenVerifier) Verify(plain string) (*auth.Identity, error) {
	if strings.TrimSpace(plain) == "" {
		return nil, ErrInvalidToken
	}
	v.mu.RLock()
	store, authSvc, publicURL := v.store, v.auth, v.publicURL
	v.mu.RUnlock()
	if store == nil || authSvc == nil {
		return nil, ErrInvalidToken
	}
	rec, err := store.LookupAccessToken(plain)
	if err != nil {
		return nil, ErrInvalidToken
	}
	if !isValidAccessTokenResource(rec.Resource, publicURL) {
		return nil, ErrInvalidToken
	}
	return lookupActiveNonAdmin(authSvc, rec.UserID)
}

func setNoCacheHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func parseOAuthForm(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "Content-Type 必须为 application/x-www-form-urlencoded")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenBodyBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "请求表单无效或超过 16 KiB 上限")
		return false
	}
	return true
}

// RegisterTokenRoute mounts POST /oauth/token on mux.
func RegisterTokenRoute(mux *http.ServeMux, store *ClientStore, authSvc *auth.Service, publicURL string) {
	mux.HandleFunc(TokenPath, func(w http.ResponseWriter, r *http.Request) {
		setNoCacheHeaders(w)
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if !parseOAuthForm(w, r) {
			return
		}
		if store == nil || authSvc == nil {
			writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "服务端尚未就绪")
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			handleAuthorizationCodeGrant(w, r, store, authSvc, publicURL)
		case "refresh_token":
			handleRefreshTokenGrant(w, r, store, authSvc, publicURL)
		default:
			writeOAuthErr(w, http.StatusBadRequest, "unsupported_grant_type", "不支持的 grant_type")
		}
	})
}

type authCodeValidationError struct {
	status int
	code   string
	desc   string
}

func (e *authCodeValidationError) Error() string { return e.code + ": " + e.desc }

func handleAuthorizationCodeGrant(w http.ResponseWriter, r *http.Request, store *ClientStore, authSvc *auth.Service, publicURL string) {
	code := r.PostForm.Get("code")
	clientID := r.PostForm.Get("client_id")
	redirectURI := r.PostForm.Get("redirect_uri")
	verifier := r.PostForm.Get("code_verifier")
	if code == "" || clientID == "" || redirectURI == "" || verifier == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "缺少必要的 authorization_code 参数")
		return
	}
	origin := RequestOrigin(r, publicURL)
	if origin == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "无法确定请求来源")
		return
	}
	expectedResource := origin + "/mcp"
	resp, _, err := store.ExchangeAuthCode(code, func(ac AuthCode) (string, error) {
		if ac.ClientID != clientID || ac.RedirectURI != redirectURI {
			return "", &authCodeValidationError{status: http.StatusBadRequest, code: "invalid_grant", desc: "client_id 或 redirect_uri 不匹配"}
		}
		if ac.CodeChallengeMethod != "S256" || !verifyPKCES256(verifier, ac.CodeChallenge) {
			return "", &authCodeValidationError{status: http.StatusBadRequest, code: "invalid_grant", desc: "PKCE 校验失败"}
		}
		storedResource := ac.Resource
		if storedResource == "" {
			storedResource = expectedResource
		}
		if storedResource != expectedResource {
			return "", &authCodeValidationError{status: http.StatusBadRequest, code: "invalid_target", desc: "resource 与预期资源不匹配"}
		}
		if reqResource := r.PostForm.Get("resource"); reqResource != "" && (reqResource != expectedResource || reqResource != storedResource) {
			return "", &authCodeValidationError{status: http.StatusBadRequest, code: "invalid_target", desc: "resource 与授权记录不匹配"}
		}
		if _, err := lookupActiveNonAdmin(authSvc, ac.UserID); err != nil {
			if errors.Is(err, ErrInvalidGrant) {
				return "", &authCodeValidationError{status: http.StatusBadRequest, code: "invalid_grant", desc: "关联用户不可用"}
			}
			return "", &authCodeValidationError{status: http.StatusInternalServerError, code: "server_error", desc: "校验用户状态失败"}
		}
		return storedResource, nil
	})
	if err != nil {
		var valErr *authCodeValidationError
		switch {
		case errors.As(err, &valErr):
			writeOAuthErr(w, valErr.status, valErr.code, valErr.desc)
		case errors.Is(err, ErrInvalidAuthCode):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "授权码无效或已过期")
		default:
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "签发令牌失败")
		}
		return
	}
	writeJSONStatus(w, http.StatusOK, resp)
}

func handleRefreshTokenGrant(w http.ResponseWriter, r *http.Request, store *ClientStore, authSvc *auth.Service, publicURL string) {
	refreshToken := r.PostForm.Get("refresh_token")
	if refreshToken == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "缺少 refresh_token")
		return
	}
	origin := RequestOrigin(r, publicURL)
	if origin == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "无法确定请求来源")
		return
	}
	expectedResource := origin + "/mcp"
	resp, err := store.RotateRefreshToken(
		refreshToken,
		r.PostForm.Get("client_id"),
		r.PostForm.Has("client_id"),
		r.PostForm.Get("resource"),
		expectedResource,
		publicURL,
		func(userID string) error {
			_, err := lookupActiveNonAdmin(authSvc, userID)
			return err
		},
	)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidTarget):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_target", "resource 与令牌绑定不匹配")
		case errors.Is(err, ErrInvalidGrant):
			writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "refresh_token 无效、已过期或已被重用")
		default:
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "刷新令牌失败")
		}
		return
	}
	writeJSONStatus(w, http.StatusOK, resp)
}

// RegisterRevokeRoute mounts POST /oauth/revoke (RFC 7009) on mux.
func RegisterRevokeRoute(mux *http.ServeMux, store *ClientStore) {
	mux.HandleFunc(RevokePath, func(w http.ResponseWriter, r *http.Request) {
		setNoCacheHeaders(w)
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if !parseOAuthForm(w, r) {
			return
		}
		if store == nil {
			writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "服务端尚未就绪")
			return
		}
		token := r.PostForm.Get("token")
		if token == "" {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "缺少 token")
			return
		}
		if err := store.RevokeToken(token, r.PostForm.Get("token_type_hint")); err != nil {
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "吊销令牌失败")
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
