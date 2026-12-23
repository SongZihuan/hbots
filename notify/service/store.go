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
	rows, err := s.db.QueryContext(ctx, `SELECT seq, recipient, user_id, role, kind, payload, read FROM inbox WHERE seq > ? AND (? = '' OR user_id = ?) AND (? = '' OR role = ?) ORDER BY seq`, q.SinceSeq, q.UserID, q.UserID, q.Role, q.Role)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Item, 0)
	for rows.Next() {
		var item Item
		var raw string
		if err := rows.Scan(&item.Seq, &item.To, &item.UserID, &item.Role, &item.Kind, &raw, &item.Read); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item.Payload); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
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

func (s *Service) insert(ctx context.Context, to, kind, role string, roleInbox bool, users []string, payload map[string]any) ([]Item, error) {
	raw, err := json.Marshal(payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || s.db == nil {
		return nil, cmp.Or(err, fmt.Errorf("notify closed"))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var stored []Item
	add := func(userID string) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO inbox(recipient, user_id, role, kind, payload) VALUES(?, ?, ?, ?, ?)`, to, userID, role, kind, string(raw))
		if err != nil {
			return err
		}
		seq, err := res.LastInsertId()
		stored = append(stored, Item{Seq: seq, To: to, UserID: userID, Role: role, Kind: kind, Payload: payload})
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
	if _, err = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS inbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, recipient TEXT NOT NULL, user_id TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, payload TEXT NOT NULL DEFAULT 'null', read INTEGER NOT NULL DEFAULT 0)`); err == nil {
		err = chmodStore(path)
	}
	if err != nil {
		_ = db.Close()
	}
	return db, err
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
