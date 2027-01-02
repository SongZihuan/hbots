package service

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// EventSink 仅使用标准库类型发布标准工单生命周期事件，签名兼容 botgate 的事件汇接口。
type EventSink interface {
	Publish(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// Ticket 表示一条通用审批工单记录；ID 与 Snapshot 在创建后不可变。
type Ticket struct {
	ID, ApproverRole, Summary, Status, DecidedBy, DecisionNote string
	Snapshot                                                   map[string]any
	CreatedAt, UpdatedAt                                       time.Time
}

// Service 将审批工单持久化至 SQLite 并在审批决策后发射事件。
type Service struct {
	db     *sql.DB
	events EventSink
	mu     sync.Mutex
}

// Open 打开或创建位于 cfg.DBPath 的 SQLite 审批工单存储。
func Open(cfg Config, events EventSink) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(cfg.DBPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := prepareStoreFile(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS tickets (id TEXT PRIMARY KEY, approver_role TEXT NOT NULL, summary TEXT NOT NULL, snapshot TEXT NOT NULL, status TEXT NOT NULL, decided_by TEXT NOT NULL, decision_note TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS ticket_events (id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id TEXT NOT NULL, name TEXT NOT NULL, actor_id TEXT NOT NULL, note TEXT NOT NULL, created_at TEXT NOT NULL, FOREIGN KEY(ticket_id) REFERENCES tickets(id));`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	restrictStorePerms(path)
	return &Service{db: db, events: events}, nil
}

// Close 释放底层 SQLite 连接句柄。
func (s *Service) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
