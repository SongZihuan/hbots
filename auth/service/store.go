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
