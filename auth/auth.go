// Package auth is the identity subsystem for Human and Bot users.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	StatusActive  = "active"
	StatusFrozen  = "frozen"
	RoleAdmin     = "admin"
	storeFileMode = 0o600
)

type Config struct {
	DBPath  string
	SignKey []byte
}

// Validate checks auth configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}

type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Roles     []string  `json:"roles"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TokenInfo struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

type storedToken struct {
	TokenInfo
	Hash string `json:"hash"`
}

type diskState struct {
	Users  []User        `json:"users"`
	Tokens []storedToken `json:"tokens"`
}

type Service struct {
	path    string
	db      *sql.DB
	mu      sync.RWMutex
	state   diskState
	signKey []byte
}

func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	db, err := openStore(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	state, err := loadState(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Service{path: cfg.DBPath, db: db, state: state, signKey: append([]byte(nil), cfg.SignKey...)}, nil
}

// Close releases the SQLite connection and WAL lock files.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *Service) InitFirstAdmin(name string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	if len(s.state.Users) > 0 {
		return nil, fmt.Errorf("auth store already initialized")
	}
	return s.createUserLocked(name, []string{RoleAdmin}, true)
}

func (s *Service) CreateUser(name string, roles []string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	return s.createUserLocked(name, roles, len(s.state.Users) == 0)
}

func (s *Service) RenameUser(id, name string) (*User, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("name is required")
	}
	return s.updateUser(id, func(u *User) error { u.Name = name; return nil })
}

func (s *Service) SetRoles(id string, roles []string) (*User, error) {
	norm, err := normalizeRoles(roles)
	if err != nil {
		return nil, err
	}
	return s.updateUser(id, func(u *User) error {
		if lastActiveAdmin(s, u) && !slices.Contains(norm, RoleAdmin) {
			return fmt.Errorf("cannot demote the last active admin")
		}
		u.Roles = norm
		return nil
	})
}

func (s *Service) FreezeUser(id string) (*User, error) {
	return s.updateUser(id, func(u *User) error {
		if lastActiveAdmin(s, u) {
			return fmt.Errorf("cannot freeze the last active admin")
		}
		u.Status = StatusFrozen
		return nil
	})
}

func (s *Service) UnfreezeUser(id string) (*User, error) {
	return s.updateUser(id, func(u *User) error { u.Status = StatusActive; return nil })
}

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

// ListUsers returns a snapshot of stored identities without token material.
func (s *Service) ListUsers() ([]User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	out := make([]User, len(s.state.Users))
	for i, user := range s.state.Users {
		out[i] = cloneUser(user)
	}
	return out, nil
}

func (s *Service) createUserLocked(name string, roles []string, forceAdmin bool) (*User, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if forceAdmin {
		roles = append(append([]string{}, roles...), RoleAdmin)
	}
	norm, err := normalizeRoles(roles)
	id, idErr := randomHex(8)
	if err != nil || idErr != nil {
		return nil, fmt.Errorf("create user")
	}
	now := time.Now().UTC()
	user := User{ID: id, Name: name, Status: StatusActive, Roles: norm, CreatedAt: now, UpdatedAt: now}
	out := cloneUser(user)
	return &out, s.commitLocked(func() { s.state.Users = append(s.state.Users, user) })
}

func (s *Service) updateUser(id string, fn func(*User) error) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	i := s.userIndex(id)
	if i < 0 {
		return nil, fmt.Errorf("user not found")
	}
	next := cloneUser(s.state.Users[i])
	if err := fn(&next); err != nil {
		return nil, err
	}
	next.UpdatedAt = time.Now().UTC()
	out := cloneUser(next)
	return &out, s.commitLocked(func() { s.state.Users[i] = next })
}

func (s *Service) userIndex(id string) int {
	return slices.IndexFunc(s.state.Users, func(u User) bool { return u.ID == id })
}

func lastActiveAdmin(s *Service, u *User) bool {
	if u.Status != StatusActive || !slices.Contains(u.Roles, RoleAdmin) {
		return false
	}
	n := 0
	for _, user := range s.state.Users {
		if user.Status == StatusActive && slices.Contains(user.Roles, RoleAdmin) {
			n++
		}
	}
	return n == 1
}

func (s *Service) reloadLocked() error {
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	state, err := loadState(s.db)
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

func (s *Service) commitLocked(apply func()) error {
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	prev := cloneState(s.state)
	apply()
	err := saveState(s.db, s.path, s.state)
	if err != nil {
		s.state = prev
	}
	return err
}

func normalizeRoles(roles []string) ([]string, error) {
	seen, out := map[string]struct{}{}, make([]string, 0, len(roles))
	for _, role := range roles {
		if role = strings.TrimSpace(role); role == "" {
			return nil, fmt.Errorf("role must not be empty")
		}
		if _, ok := seen[role]; !ok {
			seen[role], out = struct{}{}, append(out, role)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("roles must not be empty")
	}
	sort.Strings(out)
	return out, nil
}

func cloneUser(user User) User {
	user.Roles = append([]string{}, user.Roles...)
	return user
}

func cloneState(state diskState) diskState {
	return diskState{Users: append([]User{}, state.Users...), Tokens: append([]storedToken{}, state.Tokens...)}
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

func openStore(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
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
	if _, err := db.Exec(storeSchema); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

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
	return chmodStore(path)
}

func chmodStore(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, storeFileMode); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

const storeTimeLayout = "2006-01-02T15:04:05.000000000Z"

func formatTime(t time.Time) string { return t.UTC().Format(storeTimeLayout) }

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
