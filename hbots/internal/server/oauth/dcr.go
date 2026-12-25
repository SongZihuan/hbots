package oauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	RegistrationPath         = "/oauth/register"
	DefaultAuthCodeTTL       = 5 * time.Minute
	maxRegistrationBodyBytes = 64 << 10
	maxRegisteredClients     = 1024
	authCodeReplaySentinel   = "replay:revoked"
	oauthClientsSchema       = `CREATE TABLE IF NOT EXISTS oauth_clients (
	client_id TEXT PRIMARY KEY,
	client_name TEXT NOT NULL DEFAULT '',
	redirect_uris_json TEXT NOT NULL,
	grant_types_json TEXT NOT NULL,
	response_types_json TEXT NOT NULL,
	token_endpoint_auth_method TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_clients_created_at_id ON oauth_clients(created_at, client_id);`
	oauthAuthCodesSchema = `CREATE TABLE IF NOT EXISTS oauth_auth_codes (
	code_hash TEXT PRIMARY KEY,
	client_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	redirect_uri TEXT NOT NULL,
	code_challenge TEXT NOT NULL,
	code_challenge_method TEXT NOT NULL,
	resource TEXT NOT NULL DEFAULT '',
	scope TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	consumed_at INTEGER,
	family_id TEXT
);
CREATE INDEX IF NOT EXISTS idx_oauth_auth_codes_expires_at ON oauth_auth_codes(expires_at);`
	oauthAccessTokensSchema = `CREATE TABLE IF NOT EXISTS oauth_access_tokens (
	token_hash TEXT PRIMARY KEY,
	family_id TEXT NOT NULL,
	client_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	resource TEXT NOT NULL,
	scope TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	revoked_at INTEGER,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_access_tokens_family_id ON oauth_access_tokens(family_id);
CREATE INDEX IF NOT EXISTS idx_oauth_access_tokens_expires_at ON oauth_access_tokens(expires_at);`
	oauthRefreshTokensSchema = `CREATE TABLE IF NOT EXISTS oauth_refresh_tokens (
	token_hash TEXT PRIMARY KEY,
	family_id TEXT NOT NULL,
	client_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	resource TEXT NOT NULL,
	scope TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	rotated_at INTEGER,
	revoked_at INTEGER,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_oauth_refresh_tokens_family_id ON oauth_refresh_tokens(family_id);
CREATE INDEX IF NOT EXISTS idx_oauth_refresh_tokens_expires_at ON oauth_refresh_tokens(expires_at);`
)

var (
	ErrClientNotFound  = errors.New("oauth client not found")
	ErrInvalidAuthCode = errors.New("oauth auth code invalid or expired")
	reverseSchemeRE    = regexp.MustCompile(`^[a-z][a-z0-9+-]*(\.[a-z0-9+-]+)+$`)
)

type Client struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
}

func ValidateRedirectURIs(uris []string) error {
	if len(uris) == 0 {
		return errors.New("redirect_uris 不能为空")
	}
	for _, raw := range uris {
		if err := ValidateRedirectURI(raw); err != nil {
			return err
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func ValidateRedirectURI(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.Contains(raw, "#") || strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return errors.New("无效的 redirect_uri")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.User != nil || u.Opaque != "" {
		return errors.New("无效的 redirect_uri")
	}
	switch scheme := strings.ToLower(u.Scheme); scheme {
	case "https":
		if u.Host == "" || u.Hostname() == "" {
			return errors.New("https redirect_uri 必须包含主机名")
		}
	case "http":
		if u.Host == "" || !isLoopbackHost(u.Hostname()) {
			return errors.New("仅允许回环地址使用明文 http redirect_uri")
		}
	default:
		if !reverseSchemeRE.MatchString(scheme) || (u.Host == "" && u.Path == "") {
			return errors.New("不支持的 redirect_uri scheme")
		}
	}
	return nil
}

// ClientStore persists dynamically registered public OAuth clients and authorization codes.
type ClientStore struct {
	db                       *sql.DB
	now                      func() time.Time
	beforeExchangeCommitHook func()
	cimdMu                   sync.Mutex
	cimdCache                []cimdCacheEntry
	cimdClient               *http.Client
}

// AuthCode stores the metadata associated with a short-lived OAuth authorization code.
type AuthCode struct {
	ClientID            string
	UserID              string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
	Scope               string
	ExpiresAt           time.Time
}

func OpenClientStore(dbPath string) (*ClientStore, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON", "PRAGMA synchronous=NORMAL", oauthClientsSchema, oauthAuthCodesSchema, oauthAccessTokensSchema, oauthRefreshTokensSchema} {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	store := &ClientStore{db: db}
	if err := store.ensureAuthCodeFamilyColumn(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if dbPath != ":memory:" {
		for _, name := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
			if err := os.Chmod(name, 0o600); err != nil && !os.IsNotExist(err) {
				_ = db.Close()
				return nil, err
			}
		}
	}
	return store, nil
}

func (s *ClientStore) ensureAuthCodeFamilyColumn() error {
	return s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `PRAGMA table_info(oauth_auth_codes)`)
		if err != nil {
			return err
		}
		hasFamilyID := false
		for rows.Next() {
			var (
				cid       int
				name      string
				colType   string
				notNull   int
				dfltValue sql.NullString
				pk        int
			)
			if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
				_ = rows.Close()
				return err
			}
			if name == "family_id" {
				hasFamilyID = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if hasFamilyID {
			return nil
		}
		_, err = conn.ExecContext(ctx, `ALTER TABLE oauth_auth_codes ADD COLUMN family_id TEXT`)
		return err
	})
}

func (s *ClientStore) Close() error { return s.db.Close() }

func (s *ClientStore) nowTime() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

func (s *ClientStore) withImmediateTx(fn func(context.Context, *sql.Conn) error) error {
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

func (s *ClientStore) CreateClient(c Client) error {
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
		if count >= maxRegisteredClients {
			excess := count - maxRegisteredClients + 1
			if _, err := conn.ExecContext(ctx, `DELETE FROM oauth_clients WHERE client_id IN (SELECT client_id FROM oauth_clients ORDER BY created_at ASC, client_id ASC LIMIT ?)`, excess); err != nil {
				return err
			}
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO oauth_clients (client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			c.ClientID, c.ClientName, string(ru), string(gt), string(rt), c.TokenEndpointAuthMethod, c.ClientIDIssuedAt)
		return err
	})
}

func authCodeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// IssueAuthCode stores only the SHA-256 hash of a 32-byte random code and returns the plaintext code.
func (s *ClientStore) IssueAuthCode(ac AuthCode) (string, error) {
	if ac.ClientID == "" || ac.UserID == "" || ac.RedirectURI == "" || ac.CodeChallenge == "" || ac.CodeChallengeMethod != "S256" {
		return "", errors.New("授权码参数不完整或不支持的 code_challenge_method")
	}
	if ac.Scope == "" {
		ac.Scope = "mcp"
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code, now := hex.EncodeToString(raw), s.nowTime()
	expiresAt := now.Add(DefaultAuthCodeTTL).Unix()
	nowUnix := now.Unix()
	err := s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `DELETE FROM oauth_auth_codes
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
  )`, nowUnix, nowUnix-60, nowUnix, nowUnix); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO oauth_auth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, code_challenge_method, resource, scope, expires_at, consumed_at, family_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL)`,
			authCodeHash(code), ac.ClientID, ac.UserID, ac.RedirectURI, ac.CodeChallenge, ac.CodeChallengeMethod, ac.Resource, ac.Scope, expiresAt)
		return err
	})
	if err != nil {
		return "", err
	}
	return code, nil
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
		return revokeFamilyTx(ctx, conn, familyID.String, nowUnix)
	}
	_, uErr := conn.ExecContext(ctx, `UPDATE oauth_auth_codes SET family_id = ? WHERE code_hash = ? AND consumed_at IS NOT NULL AND (family_id IS NULL OR family_id = '')`, authCodeReplaySentinel, hash)
	return uErr
}

func (s *ClientStore) handleAuthCodeReplay(hash string) error {
	return s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		return handleAuthCodeReplayTx(ctx, conn, hash, s.nowTime().Unix())
	})
}

// ConsumeAuthCode atomically marks an unexpired, unused authorization code as consumed.
// Replaying an already-consumed code that is linked to a token family commits family-wide
// revocation (or marks unlinked consumed rows with a replay sentinel) before returning ErrInvalidAuthCode.
func (s *ClientStore) ConsumeAuthCode(code string) (AuthCode, error) {
	if code = strings.TrimSpace(code); code == "" {
		return AuthCode{}, ErrInvalidAuthCode
	}
	hash := authCodeHash(code)
	nowUnix := s.nowTime().Unix()
	var ac AuthCode
	var exp int64
	var outcomeErr error
	err := s.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		uErr := conn.QueryRowContext(ctx, `UPDATE oauth_auth_codes SET consumed_at = ? WHERE code_hash = ? AND consumed_at IS NULL AND expires_at > ? RETURNING client_id, user_id, redirect_uri, code_challenge, code_challenge_method, resource, scope, expires_at`,
			nowUnix, hash, nowUnix).Scan(&ac.ClientID, &ac.UserID, &ac.RedirectURI, &ac.CodeChallenge, &ac.CodeChallengeMethod, &ac.Resource, &ac.Scope, &exp)
		if uErr == nil {
			return nil
		}
		if !errors.Is(uErr, sql.ErrNoRows) {
			return uErr
		}
		if rErr := handleAuthCodeReplayTx(ctx, conn, hash, nowUnix); rErr != nil {
			return rErr
		}
		// Return nil so withImmediateTx commits any family revocation or replay sentinel instead of rolling it back.
		outcomeErr = ErrInvalidAuthCode
		return nil
	})
	if err != nil {
		return AuthCode{}, err
	}
	if outcomeErr != nil {
		return AuthCode{}, outcomeErr
	}
	ac.ExpiresAt = time.Unix(exp, 0).UTC()
	return ac, nil
}

func (s *ClientStore) GetClient(clientID string) (Client, error) {
	var c Client
	var ru, gt, rt string
	err := s.db.QueryRow(`SELECT client_id, client_name, redirect_uris_json, grant_types_json, response_types_json, token_endpoint_auth_method, created_at FROM oauth_clients WHERE client_id = ?`, clientID).
		Scan(&c.ClientID, &c.ClientName, &ru, &gt, &rt, &c.TokenEndpointAuthMethod, &c.ClientIDIssuedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Client{}, ErrClientNotFound
	}
	if err != nil {
		return Client{}, err
	}
	return c, errors.Join(json.Unmarshal([]byte(ru), &c.RedirectURIs), json.Unmarshal([]byte(gt), &c.GrantTypes), json.Unmarshal([]byte(rt), &c.ResponseTypes))
}

// RegisterRegistrationRoute mounts POST /oauth/register on mux.
func RegisterRegistrationRoute(mux *http.ServeMux, store *ClientStore) {
	mux.HandleFunc(RegistrationPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxRegistrationBodyBytes+1))
		if err != nil || len(raw) > maxRegistrationBodyBytes {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_client_metadata", "请求体无效或超过 64 KiB 上限")
			return
		}
		var req Client
		if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &req) != nil {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_client_metadata", "请求体必须是合法 JSON 对象")
			return
		}
		c, code, desc := validateRegistration(req)
		if code != "" {
			writeOAuthErr(w, http.StatusBadRequest, code, desc)
			return
		}
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "生成客户端标识失败")
			return
		}
		c.ClientID, c.ClientIDIssuedAt = "hbots_"+hex.EncodeToString(buf), time.Now().UTC().Unix()
		if err := store.CreateClient(c); err != nil {
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", "保存客户端元数据失败")
			return
		}
		writeJSONStatus(w, http.StatusCreated, c)
	})
}

func validateRegistration(req Client) (Client, string, string) {
	if err := ValidateRedirectURIs(req.RedirectURIs); err != nil {
		return Client{}, "invalid_redirect_uri", err.Error()
	}
	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	} else if authMethod != "none" {
		return Client{}, "invalid_client_metadata", "仅支持公共客户端 token_endpoint_auth_method=none"
	}
	grants := []string{"authorization_code"}
	if req.GrantTypes != nil {
		grants = make([]string, 0, len(req.GrantTypes))
		for _, gt := range req.GrantTypes {
			if gt != "authorization_code" && gt != "refresh_token" {
				return Client{}, "invalid_client_metadata", "不支持的 grant_types"
			}
			if !slices.Contains(grants, gt) {
				grants = append(grants, gt)
			}
		}
		if !slices.Contains(grants, "authorization_code") {
			return Client{}, "invalid_client_metadata", "grant_types 必须包含 authorization_code"
		}
	}
	if req.ResponseTypes != nil && (len(req.ResponseTypes) != 1 || req.ResponseTypes[0] != "code") {
		return Client{}, "invalid_client_metadata", "response_types 仅支持 [\"code\"]"
	}
	name := strings.TrimSpace(req.ClientName)
	if utf8.RuneCountInString(name) > 256 {
		return Client{}, "invalid_client_metadata", "client_name 长度超过限制"
	}
	return Client{ClientName: name, RedirectURIs: req.RedirectURIs, GrantTypes: grants, ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: authMethod}, "", ""
}

func writeOAuthErr(w http.ResponseWriter, status int, code, desc string) {
	writeJSONStatus(w, status, map[string]string{"error": code, "error_description": desc})
}
