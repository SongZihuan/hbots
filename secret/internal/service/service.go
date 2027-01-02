package service

import (
	"crypto/ecdh"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// Service 管理基于 SQLite 持久化与 AES-256-GCM 加密的密钥库。
type Service struct {
	mu     sync.Mutex
	path   string
	db     *sql.DB
	master []byte
	priv   *ecdh.PrivateKey
	items  map[string]string
}

// New 打开加密密钥库，等价于调用 [Open]。
func New(cfg Config) (*Service, error) { return Open(cfg) }

// Open 校验配置并打开加密密钥库 SQLite 数据库。
func Open(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(cfg.DBPath)
	priv, err := ecdh.X25519().NewPrivateKey(append([]byte(nil), cfg.PrivateKey...))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS secrets (
		name TEXT PRIMARY KEY,
		nonce BLOB NOT NULL,
		ciphertext BLOB NOT NULL
	)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Service{
		path:   path,
		db:     db,
		master: append([]byte(nil), cfg.MasterKey...),
		priv:   priv,
		items:  map[string]string{},
	}
	if err := s.reload(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭底层 SQLite 连接并清空句柄引用。
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}
