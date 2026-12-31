package service

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

func (s *Service) List(ctx context.Context, q ListQuery) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("notify closed")
	}
	query, args := buildListQuery(q)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Item, 0)
	for rows.Next() {
		var item Item
		var raw, rawActions string
		if err := rows.Scan(&item.Seq, &item.To, &item.UserID, &item.Role, &item.Kind, &raw, &item.Read, &rawActions); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item.Payload); err != nil {
			return nil, err
		}
		actions, err := decodeActions(rawActions)
		if err != nil {
			return nil, err
		}
		item.Actions = actions
		out = append(out, item)
	}
	return out, rows.Err()
}

func buildListQuery(q ListQuery) (string, []any) {
	roles := cleanRoles(q.Roles)
	if len(roles) == 0 {
		return `SELECT seq, recipient, user_id, role, kind, payload, read, actions FROM inbox WHERE seq > ? AND (? = '' OR user_id = ?) AND (? = '' OR role = ?) ORDER BY seq`,
			[]any{q.SinceSeq, q.UserID, q.UserID, q.Role, q.Role}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(roles)), ",")
	args := make([]any, 0, len(roles)+3)
	args = append(args, q.SinceSeq)
	var where string
	if q.UserID != "" {
		where = ` AND (user_id = ? OR (user_id = '' AND role IN (` + placeholders + `)))`
		args = append(args, q.UserID)
	} else {
		where = ` AND user_id = '' AND role IN (` + placeholders + `)`
	}
	for _, r := range roles {
		args = append(args, r)
	}
	if q.Role != "" {
		where += ` AND role = ?`
		args = append(args, q.Role)
	}
	return `SELECT seq, recipient, user_id, role, kind, payload, read, actions FROM inbox WHERE seq > ?` + where + ` ORDER BY seq`, args
}

func cleanRoles(roles []string) []string {
	if len(roles) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		if _, ok := seen[role]; ok {
			continue
		}
		seen[role] = struct{}{}
		out = append(out, role)
	}
	return out
}

func (s *Service) MarkRead(ctx context.Context, to string, seqs ...int64) error {
	to = strings.TrimSpace(to)
	if len(seqs) == 0 || to == "" {
		return nil
	}
	args := make([]any, 0, len(seqs)+2)
	for _, seq := range seqs {
		args = append(args, seq)
	}
	where, extra := "seq IN ("+strings.TrimSuffix(strings.Repeat("?,", len(seqs)), ",")+")", []any{to, to}
	if id, ok := strings.CutPrefix(to, "user:"); ok {
		where, extra = where+" AND user_id != '' AND user_id = ?", []any{strings.TrimSpace(id)}
	} else if role, ok := strings.CutPrefix(to, "role:"); ok {
		where, extra = where+" AND user_id = '' AND role = ?", []any{strings.TrimSpace(role)}
	} else {
		where += " AND ((user_id != '' AND user_id = ?) OR (user_id = '' AND role = ?))"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("notify closed")
	}
	_, err := s.db.ExecContext(ctx, "UPDATE inbox SET read = 1 WHERE "+where, append(args, extra...)...)
	return err
}

func (s *Service) insert(ctx context.Context, to, kind, role string, roleInbox bool, users []string, payload map[string]any, actions []Action) ([]Item, error) {
	raw, err := json.Marshal(payload)
	rawActions, actionErr := encodeActions(actions)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || actionErr != nil || s.db == nil {
		return nil, cmp.Or(err, actionErr, fmt.Errorf("notify closed"))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var stored []Item
	add := func(userID string) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO inbox(recipient, user_id, role, kind, payload, actions) VALUES(?, ?, ?, ?, ?, ?)`, to, userID, role, kind, string(raw), rawActions)
		if err != nil {
			return err
		}
		seq, err := res.LastInsertId()
		stored = append(stored, Item{Seq: seq, To: to, UserID: userID, Role: role, Kind: kind, Payload: payload, Actions: actions})
		return err
	}
	if roleInbox {
		users = []string{""}
	}
	for _, userID := range users {
		if err := add(userID); err != nil {
			return nil, err
		}
	}
	return stored, tx.Commit()
}

func openDB(path string) (*sql.DB, error) {
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = chmodStore(path)
	}
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS inbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, recipient TEXT NOT NULL, user_id TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, payload TEXT NOT NULL DEFAULT 'null', read INTEGER NOT NULL DEFAULT 0, actions TEXT NOT NULL DEFAULT '[]'); CREATE TABLE IF NOT EXISTS webhooks (id TEXT PRIMARY KEY, target TEXT NOT NULL, url TEXT NOT NULL, secret_ct BLOB, secret_nonce BLOB, headers_json TEXT NOT NULL DEFAULT '{}', headers_ct BLOB, headers_nonce BLOB, enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, format TEXT NOT NULL DEFAULT '', telegram_chat_id TEXT NOT NULL DEFAULT '', telegram_keyboard TEXT NOT NULL DEFAULT '')`); err == nil {
		err = ensureInboxActionsColumn(db)
	}
	if err == nil {
		err = ensureWebhookHeaderColumns(db)
	}
	if err == nil {
		err = chmodStore(path)
	}
	if err != nil {
		_ = db.Close()
	}
	return db, err
}

func ensureInboxActionsColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(inbox)`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, colType    string
			dfltValue        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return err
		}
		if name == "actions" {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec(`ALTER TABLE inbox ADD COLUMN actions TEXT NOT NULL DEFAULT '[]'`)
	return err
}

func ensureWebhookHeaderColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(webhooks)`)
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, colType    string
			dfltValue        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, col := range []string{"headers_ct", "headers_nonce"} {
		if cols[col] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE webhooks ADD COLUMN ` + col + ` BLOB`); err != nil {
			return err
		}
	}
	for _, col := range []string{"format", "telegram_chat_id", "telegram_keyboard"} {
		if cols[col] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE webhooks ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

func chmodStore(path string) error {
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	} else if !os.IsExist(err) {
		return err
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return cmp.Or(err, fmt.Errorf("db_path is a directory"))
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, 0o600); err != nil && (name == path || !os.IsNotExist(err)) {
			return err
		}
	}
	return nil
}
