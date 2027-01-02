package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	cronv3 "github.com/robfig/cron/v3"
)

// Service 管理持久化在 SQLite 中的静态与动态定时任务及其后台调度循环。
type Service struct {
	db           *sql.DB
	syncEvery    time.Duration
	loc          *time.Location
	run          Runner
	onError      func(JobSpec, error)
	triggerToken string
	mu           sync.Mutex
	jobs         []*jobRuntime
	engine       *cronv3.Cron
	runCtx       context.Context
	wg           sync.WaitGroup
	started      bool
}

// New 构造 [Service] 并在存在历史记录时重新加载持久化的任务状态。
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if len(cfg.Jobs) > 0 && cfg.Runner == nil {
		return nil, fmt.Errorf("runner is required")
	}
	db, err := openDB(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}
	tokBuf := make([]byte, 16)
	if _, err := rand.Read(tokBuf); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Service{db: db, syncEvery: cfg.SyncInterval, loc: loc, run: cfg.Runner, onError: cfg.OnError, triggerToken: hex.EncodeToString(tokBuf)}
	if err := s.syncJobs(cfg.Jobs); err != nil {
		_ = db.Close()
		return nil, err
	}
	if len(s.jobs) > 0 && s.run == nil {
		_ = db.Close()
		return nil, fmt.Errorf("runner is required")
	}
	return s, nil
}

// Close 释放底层 SQLite 连接句柄。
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
