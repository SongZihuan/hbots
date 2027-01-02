package service

import (
	"database/sql"
	"sync"
	"time"
)

// Service 管理用户、静态令牌、HMAC 签名票据、渠道绑定与 OAuth 2.1 状态。
type Service struct {
	path                     string
	db                       *sql.DB
	mu                       sync.RWMutex
	state                    diskState
	signKey                  []byte
	oauthNow                 func() time.Time
	beforeExchangeCommitHook func()
	grantMu                  sync.Mutex
	grants                   []oauthGrantEntry
	grantTTL                 time.Duration
}

// New 根据 cfg 校验并打开 SQLite 身份服务。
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
	return &Service{
		path:     cfg.DBPath,
		db:       db,
		state:    state,
		signKey:  append([]byte(nil), cfg.SignKey...),
		grantTTL: DefaultOAuthGrantTTL,
	}, nil
}

// Close 释放 SQLite 连接、WAL 锁文件并清空内存中的一次性授权码。
func (s *Service) Close() error {
	s.grantMu.Lock()
	s.grants = nil
	s.grantMu.Unlock()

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
