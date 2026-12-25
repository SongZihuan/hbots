package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

func (s *Service) oauthNowTime() time.Time {
	if s != nil && s.oauthNow != nil {
		return s.oauthNow()
	}
	return time.Now().UTC()
}

func (s *Service) grantTTLDuration() time.Duration {
	if s != nil && s.grantTTL > 0 {
		return s.grantTTL
	}
	return DefaultOAuthGrantTTL
}

func (s *Service) withImmediateTx(fn func(context.Context, *sql.Conn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	if err := fn(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

type sqlQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func lookupUserRoles(ctx context.Context, q sqlQuerier, userID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT role FROM user_roles WHERE user_id = ? ORDER BY role`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	roles := make([]string, 0)
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, err
		}
		roles = append(roles, role)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return roles, nil
}

func lookupUser(ctx context.Context, q sqlQuerier, userID string) (*User, error) {
	if userID == "" {
		return nil, nil
	}
	var u User
	var created, updated string
	err := q.QueryRowContext(ctx, `SELECT id, name, status, created_at, updated_at FROM users WHERE id = ?`, userID).
		Scan(&u.ID, &u.Name, &u.Status, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt, err = parseTime(created)
	if err != nil {
		return nil, err
	}
	u.UpdatedAt, err = parseTime(updated)
	if err != nil {
		return nil, err
	}
	u.Roles, err = lookupUserRoles(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func lookupActiveNonAdmin(ctx context.Context, q sqlQuerier, userID string) (*User, error) {
	u, err := lookupUser(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	if u == nil || u.Status != StatusActive || slices.Contains(u.Roles, RoleAdmin) {
		return nil, ErrOAuthInvalidGrant
	}
	return u, nil
}

func lookupUserByIDOrName(ctx context.Context, q sqlQuerier, target string) (*User, error) {
	if u, err := lookupUser(ctx, q, target); err != nil {
		return nil, err
	} else if u != nil {
		return u, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id, name, status, created_at, updated_at FROM users WHERE name = ? ORDER BY created_at, id`, target)
	if err != nil {
		return nil, err
	}
	var matched []User
	for rows.Next() {
		var u User
		var created, updated string
		if sErr := rows.Scan(&u.ID, &u.Name, &u.Status, &created, &updated); sErr != nil {
			_ = rows.Close()
			return nil, sErr
		}
		if u.CreatedAt, err = parseTime(created); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if u.UpdatedAt, err = parseTime(updated); err != nil {
			_ = rows.Close()
			return nil, err
		}
		matched = append(matched, u)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, rErr
	}
	if cErr := rows.Close(); cErr != nil {
		return nil, cErr
	}
	if len(matched) == 0 {
		return nil, ErrOAuthUserNotFound
	}
	if len(matched) > 1 {
		return nil, ErrOAuthUserAmbiguous
	}
	u := matched[0]
	u.Roles, err = lookupUserRoles(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func validateOAuthClientRegistration(req OAuthClient) (OAuthClient, error) {
	if err := ValidateOAuthRedirectURIs(req.RedirectURIs); err != nil {
		return OAuthClient{}, err
	}
	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	} else if authMethod != "none" {
		return OAuthClient{}, fmt.Errorf("%w: 仅支持公共客户端 token_endpoint_auth_method=none", ErrOAuthInvalidClientMetadata)
	}
	grants := []string{"authorization_code"}
	if req.GrantTypes != nil {
		grants = make([]string, 0, len(req.GrantTypes))
		for _, gt := range req.GrantTypes {
			if gt != "authorization_code" && gt != "refresh_token" {
				return OAuthClient{}, fmt.Errorf("%w: 不支持的 grant_types", ErrOAuthInvalidClientMetadata)
			}
			if !slices.Contains(grants, gt) {
				grants = append(grants, gt)
			}
		}
		if !slices.Contains(grants, "authorization_code") {
			return OAuthClient{}, fmt.Errorf("%w: grant_types 必须包含 authorization_code", ErrOAuthInvalidClientMetadata)
		}
	}
	if req.ResponseTypes != nil && (len(req.ResponseTypes) != 1 || req.ResponseTypes[0] != "code") {
		return OAuthClient{}, fmt.Errorf("%w: response_types 仅支持 [\"code\"]", ErrOAuthInvalidClientMetadata)
	}
	name := strings.TrimSpace(req.ClientName)
	if utf8.RuneCountInString(name) > 256 {
		return OAuthClient{}, fmt.Errorf("%w: client_name 长度超过限制", ErrOAuthInvalidClientMetadata)
	}
	return OAuthClient{
		ClientName:              name,
		RedirectURIs:            slices.Clone(req.RedirectURIs),
		GrantTypes:              grants,
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: authMethod,
	}, nil
}

// RegisterOAuthClient validates and persists a dynamically registered public OAuth client.
func (s *Service) RegisterOAuthClient(req OAuthClient) (OAuthClient, error) {
	c, err := validateOAuthClientRegistration(req)
	if err != nil {
		return OAuthClient{}, err
	}
	idSuffix, err := randomHex(16)
	if err != nil {
		return OAuthClient{}, err
	}
	c.ClientID = "hbots_" + idSuffix
	c.ClientIDIssuedAt = s.oauthNowTime().Unix()
	if err := s.createOAuthClient(c); err != nil {
		return OAuthClient{}, err
	}
	return c, nil
}

func (s *Service) createOAuthClient(c OAuthClient) error {
	ru, e1 := json.Marshal(c.RedirectURIs)
	gt, e2 := json.Marshal(c.GrantTypes)
	rt, e3 := json.Marshal(c.ResponseTypes)
	if err := errors.Join(e1, e2, e3); err != nil {
		return err
	}
	return s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		var count int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_clients`).Scan(&count); err != nil {
			return err
		}
		if count >= maxRegisteredOAuthClients {
			excess := count - maxRegisteredOAuthClients + 1
			if _, err := conn.ExecContext(ctx, `DELETE FROM oauth_clients WHERE client_id IN (SELECT client_id FROM oauth_clients ORDER BY created_at ASC, client_id ASC LIMIT ?)`, excess); err != nil {
				return err
			}
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO oauth_clients (client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			c.ClientID, c.ClientName, string(ru), string(gt), string(rt), c.TokenEndpointAuthMethod, c.ClientIDIssuedAt)
		return err
	})
}

// GetOAuthClient loads a dynamically registered OAuth client by ID.
func (s *Service) GetOAuthClient(clientID string) (OAuthClient, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return OAuthClient{}, fmt.Errorf("auth store is closed")
	}
	var c OAuthClient
	var ru, gt, rt string
	err := s.db.QueryRow(`SELECT client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at FROM oauth_clients WHERE client_id = ?`, clientID).
		Scan(&c.ClientID, &c.ClientName, &ru, &gt, &rt, &c.TokenEndpointAuthMethod, &c.ClientIDIssuedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthClient{}, ErrOAuthClientNotFound
	}
	if err != nil {
		return OAuthClient{}, err
	}
	return c, errors.Join(json.Unmarshal([]byte(ru), &c.RedirectURIs), json.Unmarshal([]byte(gt), &c.GrantTypes), json.Unmarshal([]byte(rt), &c.ResponseTypes))
}

// IssueOAuthGrant generates an in-memory one-time OAuth grant code for an active non-admin user.
func (s *Service) IssueOAuthGrant(userIDOrName string) (OAuthGrant, error) {
	target := strings.TrimSpace(userIDOrName)
	if target == "" {
		return OAuthGrant{}, ErrOAuthUserRequired
	}
	s.mu.RLock()
	if s.db == nil {
		s.mu.RUnlock()
		return OAuthGrant{}, fmt.Errorf("auth store is closed")
	}
	u, err := lookupUserByIDOrName(context.Background(), s.db, target)
	s.mu.RUnlock()
	if err != nil {
		return OAuthGrant{}, err
	}
	if u.Status != StatusActive {
		return OAuthGrant{}, ErrOAuthUserUnavailable
	}
	if slices.Contains(u.Roles, RoleAdmin) {
		return OAuthGrant{}, ErrOAuthAdminForbidden
	}
	code, err := randomHex(32)
	if err != nil {
		return OAuthGrant{}, err
	}
	now := s.oauthNowTime()
	res := OAuthGrant{
		Code:      code,
		UserID:    u.ID,
		Username:  u.Name,
		ExpiresAt: now.Add(s.grantTTLDuration()),
	}
	digest := sha256.Sum256([]byte(code))
	s.grantMu.Lock()
	s.grants = slices.DeleteFunc(s.grants, func(e oauthGrantEntry) bool { return !now.Before(e.expiresAt) })
	if len(s.grants) >= maxOAuthGrants {
		s.grants = s.grants[1:]
	}
	s.grants = append(s.grants, oauthGrantEntry{
		hash:      digest,
		expiresAt: res.ExpiresAt,
		userID:    u.ID,
		username:  u.Name,
	})
	s.grantMu.Unlock()
	return res, nil
}

// ConsumeOAuthGrant verifies and removes a one-time OAuth grant code, re-checking user status and roles.
func (s *Service) ConsumeOAuthGrant(code string) (*User, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, ErrOAuthInvalidGrantCode
	}
	digest := sha256.Sum256([]byte(code))
	now := s.oauthNowTime()

	s.grantMu.Lock()
	s.grants = slices.DeleteFunc(s.grants, func(e oauthGrantEntry) bool { return !now.Before(e.expiresAt) })
	matched, dummy := -1, [sha256.Size]byte{}
	if len(s.grants) == 0 {
		_ = subtle.ConstantTimeCompare(digest[:], dummy[:])
	}
	for i := range s.grants {
		if subtle.ConstantTimeCompare(s.grants[i].hash[:], digest[:]) == 1 {
			matched = i
		}
	}
	var entry oauthGrantEntry
	if matched >= 0 {
		entry = s.grants[matched]
		s.grants = slices.Delete(s.grants, matched, matched+1)
	}
	s.grantMu.Unlock()

	if matched < 0 {
		return nil, ErrOAuthInvalidGrantCode
	}

	s.mu.RLock()
	if s.db == nil {
		s.mu.RUnlock()
		return nil, fmt.Errorf("auth store is closed")
	}
	u, err := lookupActiveNonAdmin(context.Background(), s.db, entry.userID)
	s.mu.RUnlock()
	if err != nil {
		if errors.Is(err, ErrOAuthInvalidGrant) {
			return nil, ErrOAuthInvalidGrantCode
		}
		return nil, err
	}
	return u, nil
}

// IssueOAuthAuthCode stores only the SHA-256 hash of a 32-byte random authorization code.
func (s *Service) IssueOAuthAuthCode(ac OAuthAuthCode) (string, error) {
	if ac.ClientID == "" || ac.UserID == "" || ac.RedirectURI == "" || ac.CodeChallenge == "" || ac.CodeChallengeMethod != "S256" {
		return "", errors.New("授权码参数不完整或不支持的 code_challenge_method")
	}
	if ac.Scope == "" {
		ac.Scope = "mcp"
	}
	code, err := randomHex(32)
	if err != nil {
		return "", err
	}
	now := s.oauthNowTime()
	nowUnix := now.Unix()
	expiresAt := now.Add(DefaultOAuthAuthCodeTTL).Unix()
	err = s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		if _, uErr := lookupActiveNonAdmin(ctx, conn, ac.UserID); uErr != nil {
			return uErr
		}
		if _, dErr := conn.ExecContext(ctx, `DELETE FROM oauth_auth_codes
WHERE expires_at <= ?
  AND (
    consumed_at IS NULL
    OR (
      consumed_at <= ?
      AND (
        family_id IS NULL OR family_id = ''
        OR (
          NOT EXISTS (
            SELECT 1 FROM oauth_refresh_tokens r
            WHERE r.family_id = oauth_auth_codes.family_id
              AND (r.revoked_at IS NULL OR r.revoked_at = 0)
              AND r.expires_at > ?
          )
          AND NOT EXISTS (
            SELECT 1 FROM oauth_access_tokens a
            WHERE a.family_id = oauth_auth_codes.family_id
              AND (a.revoked_at IS NULL OR a.revoked_at = 0)
              AND a.expires_at > ?
          )
        )
      )
    )
  )`, nowUnix, nowUnix-60, nowUnix, nowUnix); dErr != nil {
			return dErr
		}
		_, iErr := conn.ExecContext(ctx, `INSERT INTO oauth_auth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, code_challenge_method, resource, scope, expires_at, consumed_at, family_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL)`,
			hashToken(code), ac.ClientID, ac.UserID, ac.RedirectURI, ac.CodeChallenge, ac.CodeChallengeMethod, ac.Resource, ac.Scope, expiresAt)
		return iErr
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

func insertOAuthTokenPairTx(ctx context.Context, conn *sql.Conn, familyID, clientID, userID, resource, scope string, now time.Time) (OAuthTokenResponse, error) {
	if scope == "" {
		scope = "mcp"
	}
	accessToken, err := randomHex(32)
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	refreshToken, err := randomHex(32)
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	nowUnix := now.Unix()
	accessExp := now.Add(DefaultOAuthAccessTokenTTL).Unix()
	refreshExp := now.Add(DefaultOAuthRefreshTokenTTL).Unix()
	if _, err := conn.ExecContext(ctx, `INSERT INTO oauth_access_tokens (token_hash, family_id, client_id, user_id, resource, scope, expires_at, revoked_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?)`,
		hashToken(accessToken), familyID, clientID, userID, resource, scope, accessExp, nowUnix); err != nil {
		return OAuthTokenResponse{}, err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO oauth_refresh_tokens (token_hash, family_id, client_id, user_id, resource, scope, expires_at, rotated_at, revoked_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?)`,
		hashToken(refreshToken), familyID, clientID, userID, resource, scope, refreshExp, nowUnix); err != nil {
		return OAuthTokenResponse{}, err
	}
	return OAuthTokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    int64(DefaultOAuthAccessTokenTTL / time.Second),
		RefreshToken: refreshToken,
		Scope:        scope,
	}, nil
}

func revokeOAuthFamilyTx(ctx context.Context, conn *sql.Conn, familyID string, nowUnix int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE oauth_refresh_tokens SET revoked_at = ? WHERE family_id = ? AND (revoked_at IS NULL OR revoked_at = 0)`, nowUnix, familyID); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, `UPDATE oauth_access_tokens SET revoked_at = ? WHERE family_id = ? AND (revoked_at IS NULL OR revoked_at = 0)`, nowUnix, familyID)
	return err
}

func handleAuthCodeReplayTx(ctx context.Context, conn *sql.Conn, hash string, nowUnix int64) error {
	var consumedAt sql.NullInt64
	var familyID sql.NullString
	qErr := conn.QueryRowContext(ctx, `SELECT consumed_at, family_id FROM oauth_auth_codes WHERE code_hash = ?`, hash).Scan(&consumedAt, &familyID)
	if errors.Is(qErr, sql.ErrNoRows) {
		return nil
	}
	if qErr != nil {
		return qErr
	}
	if !consumedAt.Valid || consumedAt.Int64 == 0 {
		return nil
	}
	if familyID.Valid && familyID.String != "" {
		if familyID.String == authCodeReplaySentinel {
			return nil
		}
		return revokeOAuthFamilyTx(ctx, conn, familyID.String, nowUnix)
	}
	_, uErr := conn.ExecContext(ctx, `UPDATE oauth_auth_codes SET family_id = ? WHERE code_hash = ? AND consumed_at IS NOT NULL AND (family_id IS NULL OR family_id = '')`, authCodeReplaySentinel, hash)
	return uErr
}

func (s *Service) handleAuthCodeReplay(hash string) error {
	return s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		return handleAuthCodeReplayTx(ctx, conn, hash, s.oauthNowTime().Unix())
	})
}

// ExchangeOAuthAuthCode validates an authorization code (without consuming on PKCE/param failure),
// atomically consumes it and issues a linked token pair, and revokes the family on replay.
func (s *Service) ExchangeOAuthAuthCode(req OAuthCodeExchangeRequest) (OAuthTokenResponse, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return OAuthTokenResponse{}, ErrOAuthInvalidAuthCode
	}
	if req.ClientID == "" || req.RedirectURI == "" || req.CodeVerifier == "" || req.ExpectedResource == "" {
		return OAuthTokenResponse{}, ErrOAuthInvalidGrant
	}
	hash := hashToken(code)
	nowUnix := s.oauthNowTime().Unix()

	var ac OAuthAuthCode
	var exp int64
	var consumedAt sql.NullInt64

	s.mu.RLock()
	if s.db == nil {
		s.mu.RUnlock()
		return OAuthTokenResponse{}, fmt.Errorf("auth store is closed")
	}
	qErr := s.db.QueryRow(`SELECT client_id, user_id, redirect_uri, code_challenge, code_challenge_method, resource, scope, expires_at, consumed_at FROM oauth_auth_codes WHERE code_hash = ?`, hash).
		Scan(&ac.ClientID, &ac.UserID, &ac.RedirectURI, &ac.CodeChallenge, &ac.CodeChallengeMethod, &ac.Resource, &ac.Scope, &exp, &consumedAt)
	s.mu.RUnlock()

	if errors.Is(qErr, sql.ErrNoRows) {
		return OAuthTokenResponse{}, ErrOAuthInvalidAuthCode
	}
	if qErr != nil {
		return OAuthTokenResponse{}, qErr
	}
	if consumedAt.Valid && consumedAt.Int64 != 0 {
		if rErr := s.handleAuthCodeReplay(hash); rErr != nil {
			return OAuthTokenResponse{}, rErr
		}
		return OAuthTokenResponse{}, ErrOAuthInvalidAuthCode
	}
	if exp <= nowUnix {
		return OAuthTokenResponse{}, ErrOAuthInvalidAuthCode
	}
	ac.ExpiresAt = time.Unix(exp, 0).UTC()

	if ac.ClientID != req.ClientID || ac.RedirectURI != req.RedirectURI {
		return OAuthTokenResponse{}, ErrOAuthInvalidGrant
	}
	if ac.CodeChallengeMethod != "S256" || !verifyPKCES256(req.CodeVerifier, ac.CodeChallenge) {
		return OAuthTokenResponse{}, ErrOAuthInvalidGrant
	}
	storedResource := ac.Resource
	if storedResource == "" {
		storedResource = req.ExpectedResource
	}
	if storedResource != req.ExpectedResource {
		return OAuthTokenResponse{}, ErrOAuthInvalidTarget
	}
	if req.RequestedResource != "" && (req.RequestedResource != req.ExpectedResource || req.RequestedResource != storedResource) {
		return OAuthTokenResponse{}, ErrOAuthInvalidTarget
	}

	familyID, err := randomHex(16)
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	var resp OAuthTokenResponse
	var outcomeErr error
	err = s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		if _, uErr := lookupActiveNonAdmin(ctx, conn, ac.UserID); uErr != nil {
			return uErr
		}
		txNow := s.oauthNowTime()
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
			outcomeErr = ErrOAuthInvalidAuthCode
			return nil
		}
		if _, dErr := conn.ExecContext(ctx, `DELETE FROM oauth_access_tokens WHERE expires_at <= ?`, txNowUnix); dErr != nil {
			return dErr
		}
		var insErr error
		resp, insErr = insertOAuthTokenPairTx(ctx, conn, familyID, ac.ClientID, ac.UserID, storedResource, ac.Scope, txNow)
		if insErr != nil {
			return insErr
		}
		if s.beforeExchangeCommitHook != nil {
			s.beforeExchangeCommitHook()
		}
		return nil
	})
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	if outcomeErr != nil {
		return OAuthTokenResponse{}, outcomeErr
	}
	return resp, nil
}

// RotateOAuthRefreshToken atomically rotates a refresh token within its family.
// Reusing a rotated or revoked refresh token commits family-wide revocation before returning ErrOAuthInvalidGrant.
func (s *Service) RotateOAuthRefreshToken(req OAuthRefreshRequest) (OAuthTokenResponse, error) {
	refreshToken := strings.TrimSpace(req.RefreshToken)
	if refreshToken == "" {
		return OAuthTokenResponse{}, ErrOAuthInvalidGrant
	}
	hash := hashToken(refreshToken)
	now := s.oauthNowTime()
	nowUnix := now.Unix()
	var resp OAuthTokenResponse
	var outcomeErr error
	err := s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		var familyID, recClientID, userID, resource, scope string
		var expiresAt int64
		var rotatedAt, revokedAt sql.NullInt64
		qErr := conn.QueryRowContext(ctx, `SELECT family_id, client_id, user_id, resource, scope, expires_at, rotated_at, revoked_at FROM oauth_refresh_tokens WHERE token_hash = ?`, hash).
			Scan(&familyID, &recClientID, &userID, &resource, &scope, &expiresAt, &rotatedAt, &revokedAt)
		if errors.Is(qErr, sql.ErrNoRows) {
			return ErrOAuthInvalidGrant
		}
		if qErr != nil {
			return qErr
		}
		if (rotatedAt.Valid && rotatedAt.Int64 != 0) || (revokedAt.Valid && revokedAt.Int64 != 0) {
			if rErr := revokeOAuthFamilyTx(ctx, conn, familyID, nowUnix); rErr != nil {
				return rErr
			}
			// Return nil so withImmediateTx commits the family revocation instead of rolling it back.
			outcomeErr = ErrOAuthInvalidGrant
			return nil
		}
		if expiresAt <= nowUnix {
			return ErrOAuthInvalidGrant
		}
		if req.HasClientID && req.ClientID != recClientID {
			return ErrOAuthInvalidGrant
		}
		if req.RequestedResource != "" && (req.RequestedResource != resource || req.RequestedResource != req.ExpectedResource) {
			return ErrOAuthInvalidTarget
		}
		if !isValidAccessTokenResource(resource, req.PublicURL) {
			return ErrOAuthInvalidGrant
		}
		if _, uErr := lookupActiveNonAdmin(ctx, conn, userID); uErr != nil {
			return uErr
		}
		if _, uErr := conn.ExecContext(ctx, `UPDATE oauth_refresh_tokens SET rotated_at = ? WHERE token_hash = ?`, nowUnix, hash); uErr != nil {
			return uErr
		}
		var insErr error
		resp, insErr = insertOAuthTokenPairTx(ctx, conn, familyID, recClientID, userID, resource, scope, now)
		return insErr
	})
	if err != nil {
		return OAuthTokenResponse{}, err
	}
	if outcomeErr != nil {
		return OAuthTokenResponse{}, outcomeErr
	}
	return resp, nil
}

// RevokeOAuthToken revokes an access token or the entire token family of a refresh token.
// Unknown tokens are treated as no-ops per RFC 7009.
func (s *Service) RevokeOAuthToken(plain, hint string) error {
	token := strings.TrimSpace(plain)
	if token == "" {
		return nil
	}
	hash := hashToken(token)
	nowUnix := s.oauthNowTime().Unix()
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
			if err := revokeOAuthFamilyTx(ctx, conn, familyID, nowUnix); err != nil {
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

// VerifyOAuthAccessToken validates an OAuth access token, its audience binding,
// and the backing user's current active non-admin status.
func (s *Service) VerifyOAuthAccessToken(plain, publicURL string) (*User, error) {
	token := strings.TrimSpace(plain)
	if token == "" {
		return nil, ErrOAuthInvalidToken
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return nil, ErrOAuthInvalidToken
	}
	var userID, resource string
	err := s.db.QueryRow(`SELECT user_id, resource FROM oauth_access_tokens WHERE token_hash = ? AND (revoked_at IS NULL OR revoked_at = 0) AND expires_at > ?`,
		hashToken(token), s.oauthNowTime().Unix()).Scan(&userID, &resource)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOAuthInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if !isValidAccessTokenResource(resource, publicURL) {
		return nil, ErrOAuthInvalidToken
	}
	u, err := lookupActiveNonAdmin(context.Background(), s.db, userID)
	if err != nil {
		if errors.Is(err, ErrOAuthInvalidGrant) {
			return nil, ErrOAuthInvalidToken
		}
		return nil, err
	}
	out := cloneUser(*u)
	return &out, nil
}

// ListOAuthSessions returns active (unrevoked, unexpired) OAuth token families for userID.
func (s *Service) ListOAuthSessions(userID string) ([]OAuthSessionInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return nil, fmt.Errorf("auth store is closed")
	}
	ctx := context.Background()
	u, err := lookupUser(ctx, s.db, userID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, fmt.Errorf("user not found")
	}
	nowUnix := s.oauthNowTime().Unix()
	rows, err := s.db.QueryContext(ctx, `SELECT family_id, MIN(client_id), MIN(resource), MIN(scope), MIN(created_at), MAX(expires_at)
FROM (
	SELECT family_id, client_id, resource, scope, created_at, expires_at
	FROM oauth_refresh_tokens
	WHERE user_id = ? AND (revoked_at IS NULL OR revoked_at = 0) AND expires_at > ?
	UNION ALL
	SELECT family_id, client_id, resource, scope, created_at, expires_at
	FROM oauth_access_tokens
	WHERE user_id = ? AND (revoked_at IS NULL OR revoked_at = 0) AND expires_at > ?
)
GROUP BY family_id
ORDER BY MIN(created_at) ASC, family_id ASC`, userID, nowUnix, userID, nowUnix)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]OAuthSessionInfo, 0)
	for rows.Next() {
		var item OAuthSessionInfo
		var createdAt, expiresAt int64
		if err := rows.Scan(&item.FamilyID, &item.ClientID, &item.Resource, &item.Scope, &createdAt, &expiresAt); err != nil {
			return nil, err
		}
		item.UserID = userID
		item.CreatedAt = time.Unix(createdAt, 0).UTC()
		item.ExpiresAt = time.Unix(expiresAt, 0).UTC()
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeOAuthSession revokes all access and refresh tokens in the given family belonging to userID.
func (s *Service) RevokeOAuthSession(userID, familyID string) error {
	nowUnix := s.oauthNowTime().Unix()
	return s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		u, err := lookupUser(ctx, conn, userID)
		if err != nil {
			return err
		}
		if u == nil {
			return fmt.Errorf("user not found")
		}
		var found int
		err = conn.QueryRowContext(ctx, `SELECT 1 FROM (
			SELECT family_id FROM oauth_refresh_tokens WHERE user_id = ? AND family_id = ?
			UNION ALL
			SELECT family_id FROM oauth_access_tokens WHERE user_id = ? AND family_id = ?
		) LIMIT 1`, userID, familyID, userID, familyID).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("oauth session not found")
		}
		if err != nil {
			return err
		}
		return revokeOAuthFamilyTx(ctx, conn, familyID, nowUnix)
	})
}
