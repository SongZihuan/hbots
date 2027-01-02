package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
)

// SQLiteStore 使用 WAL 模式的 SQLite 数据库实现 common/store.RunStore 接口。
// 内核仅维护 runs 一张核心表，其余业务数据归属各独立插件模块。
type SQLiteStore struct {
	db *sql.DB
}

var _ commonstore.RunStore = (*SQLiteStore)(nil)

// OpenSQLite 打开（或在不存在时创建）指定路径的 SQLite 数据库并初始化表结构。
func OpenSQLite(path string) (*SQLiteStore, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &SQLiteStore{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭底层数据库连接。
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

// migrate 创建内核所需的 runs 表（若尚不存在）。
func (s *SQLiteStore) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS runs (
	id            TEXT PRIMARY KEY,
	pipeline_name TEXT NOT NULL,
	actor_id      TEXT NOT NULL DEFAULT '',
	inputs        TEXT NOT NULL DEFAULT '{}',
	status        TEXT NOT NULL,
	error         TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	return nil
}
