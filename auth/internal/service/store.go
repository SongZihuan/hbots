package service

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	_ "modernc.org/sqlite"
)

// openStore 打开或初始化 SQLite 身份数据库，配置 WAL、外键并设置文件权限。
func openStore(path string) (*sql.DB, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	for _, schema := range []string{
		storeSchema,
		channelBindingsSchema,
		oauthClientsSchema,
		oauthAuthCodesSchema,
		oauthAccessTokensSchema,
		oauthRefreshTokensSchema,
	} {
		if _, err := db.Exec(schema); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if path != ":memory:" {
		if err := chmodStore(path); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

// storeSchema 定义用户、角色与静态令牌表结构。
const storeSchema = `
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('active', 'frozen')),
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS user_roles (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	PRIMARY KEY (user_id, role)
);
CREATE TABLE IF NOT EXISTS tokens (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id),
	hash TEXT NOT NULL UNIQUE,
	created_at TEXT NOT NULL,
	revoked INTEGER NOT NULL DEFAULT 0 CHECK (revoked IN (0, 1))
);
CREATE INDEX IF NOT EXISTS idx_tokens_user_id ON tokens(user_id);
`

// channelBindingsSchema 保存外部渠道用户与 hbots 用户的对应关系。
// 不设外键：saveState 会整表重写 users，级联删除会误清绑定。
const channelBindingsSchema = `
CREATE TABLE IF NOT EXISTS channel_bindings (
	channel TEXT NOT NULL,
	external_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (channel, external_id)
);
`

// OAuth 客户端、授权码、访问令牌与刷新令牌表结构定义。
const (
	oauthClientsSchema = `CREATE TABLE IF NOT EXISTS oauth_clients (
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

// loadState 从 SQLite 读取全部用户与静态令牌记录。
func loadState(db *sql.DB) (diskState, error) {
	users, err := loadUsers(db)
	if err != nil {
		return diskState{}, err
	}
	tokens, err := loadTokens(db)
	if err != nil {
		return diskState{}, err
	}
	return diskState{Users: users, Tokens: tokens}, nil
}

// loadUsers 从 SQLite 读取全部用户及其关联角色并按创建时间排序。
func loadUsers(db *sql.DB) ([]User, error) {
	rows, err := db.Query(`SELECT id, name, status, created_at, updated_at FROM users ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	users := make([]User, 0)
	index := map[string]int{}
	for rows.Next() {
		var user User
		var created, updated string
		if err := rows.Scan(&user.ID, &user.Name, &user.Status, &created, &updated); err != nil {
			_ = rows.Close()
			return nil, err
		}
		user.CreatedAt, err = parseTime(created)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		user.UpdatedAt, err = parseTime(updated)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		user.Roles = []string{}
		index[user.ID] = len(users)
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	roleRows, err := db.Query(`SELECT user_id, role FROM user_roles ORDER BY user_id, role`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = roleRows.Close() }()
	for roleRows.Next() {
		var userID, role string
		if err := roleRows.Scan(&userID, &role); err != nil {
			return nil, err
		}
		i, ok := index[userID]
		if !ok {
			return nil, fmt.Errorf("role %q references missing user", role)
		}
		users[i].Roles = append(users[i].Roles, role)
	}
	if err := roleRows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(users, func(i, j int) bool {
		if users[i].CreatedAt.Equal(users[j].CreatedAt) {
			return users[i].ID < users[j].ID
		}
		return users[i].CreatedAt.Before(users[j].CreatedAt)
	})
	return users, nil
}

// loadTokens 从 SQLite 读取全部静态令牌记录并按创建时间排序。
func loadTokens(db *sql.DB) ([]storedToken, error) {
	rows, err := db.Query(`SELECT id, user_id, hash, created_at, revoked FROM tokens ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	tokens := make([]storedToken, 0)
	for rows.Next() {
		var rec storedToken
		var created string
		var revoked int
		if err := rows.Scan(&rec.ID, &rec.UserID, &rec.Hash, &created, &revoked); err != nil {
			return nil, err
		}
		rec.CreatedAt, err = parseTime(created)
		if err != nil {
			return nil, err
		}
		rec.Revoked = revoked == 1
		tokens = append(tokens, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(tokens, func(i, j int) bool {
		if tokens[i].CreatedAt.Equal(tokens[j].CreatedAt) {
			return tokens[i].ID < tokens[j].ID
		}
		return tokens[i].CreatedAt.Before(tokens[j].CreatedAt)
	})
	return tokens, nil
}

// saveState 在单个事务内整表重写用户、角色与静态令牌状态。
func saveState(db *sql.DB, path string, state diskState) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{`DELETE FROM tokens`, `DELETE FROM user_roles`, `DELETE FROM users`} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	for _, user := range state.Users {
		if _, err := tx.Exec(`INSERT INTO users (id, name, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			user.ID, user.Name, user.Status, formatTime(user.CreatedAt), formatTime(user.UpdatedAt)); err != nil {
			return err
		}
		for _, role := range user.Roles {
			if _, err := tx.Exec(`INSERT INTO user_roles (user_id, role) VALUES (?, ?)`, user.ID, role); err != nil {
				return err
			}
		}
	}
	for _, rec := range state.Tokens {
		revoked := 0
		if rec.Revoked {
			revoked = 1
		}
		if _, err := tx.Exec(`INSERT INTO tokens (id, user_id, hash, created_at, revoked) VALUES (?, ?, ?, ?, ?)`,
			rec.ID, rec.UserID, rec.Hash, formatTime(rec.CreatedAt), revoked); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if path == ":memory:" {
		return nil
	}
	return chmodStore(path)
}

// chmodStore 收紧 SQLite 主文件及其 WAL/SHM 附属文件的权限。
func chmodStore(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, storeFileMode); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// storeTimeLayout 定义 SQLite 持久化使用的 UTC 时间格式。
const storeTimeLayout = "2006-01-02T15:04:05.000000000Z"

// formatTime 将时间格式化为统一的 UTC 字符串。
func formatTime(t time.Time) string { return t.UTC().Format(storeTimeLayout) }

// parseTime 解析持久化时间字符串，兼容纳秒与秒级 RFC 3339 格式。
func parseTime(value string) (time.Time, error) {
	if ts, err := time.Parse(storeTimeLayout, value); err == nil {
		return ts.UTC(), nil
	}
	if ts, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return ts.UTC(), nil
	}
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, err
	}
	return ts.UTC(), nil
}
