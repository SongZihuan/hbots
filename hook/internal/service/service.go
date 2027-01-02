package service

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Service 负责校验入站回调、持久化去重并异步分发目标流水线。
type Service struct {
	cfg      Config
	db       *sql.DB
	byName   map[string]Endpoint
	mux      *http.ServeMux
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	reqs     sync.WaitGroup
	inflight sync.Map
	mu       sync.Mutex
	closed   bool
}

// New 打开回调事件数据库并准备 HTTP 处理器。
func New(cfg Config) (*Service, error) {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 1 << 20
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if len(cfg.Endpoints) > 0 && (cfg.Secrets == nil || cfg.Runner == nil) {
		return nil, fmt.Errorf("secrets and runner are required")
	}
	s := &Service{cfg: cfg, byName: map[string]Endpoint{}, mux: http.NewServeMux()}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	for _, ep := range cfg.Endpoints {
		ep.Name = strings.TrimSpace(ep.Name)
		ep.SecretHeader = strings.TrimSpace(ep.SecretHeader)
		ep.SecretName = strings.TrimSpace(ep.SecretName)
		ep.DedupPath = strings.TrimSpace(ep.DedupPath)
		ep.Pipeline = strings.TrimSpace(ep.Pipeline)
		s.byName[ep.Name] = ep
	}
	s.mux.HandleFunc("POST /v1/hooks/{name}", s.handle)
	if len(cfg.Endpoints) == 0 {
		return s, nil
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", cfg.DBPath)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS hook_events (endpoint TEXT NOT NULL, dedup_key TEXT NOT NULL, payload TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (endpoint, dedup_key))`); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(cfg.DBPath, 0o600)
	s.db = db
	return s, nil
}

// Handler 返回处理入站回调的 HTTP 处理器。
func (s *Service) Handler() http.Handler { return s }

// Status 返回已配置的回调端点名称列表。
func (s *Service) Status() any {
	names := make([]string, 0, len(s.byName))
	for name := range s.byName {
		names = append(names, name)
	}
	return names
}

// ServeHTTP 在关闭保护与在途请求计数下转发 HTTP 请求至内部路由。
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	s.reqs.Add(1)
	s.mu.Unlock()
	defer s.reqs.Done()
	s.mux.ServeHTTP(w, r)
}

// handle 执行端点查找、常量时间密钥校验、载荷解析、去重落库与异步派发。
func (s *Service) handle(w http.ResponseWriter, r *http.Request) {
	ep, ok := s.byName[r.PathValue("name")]
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	want, err := s.cfg.Secrets.Get(r.Context(), ep.SecretName)
	if err != nil || want == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(ep.SecretHeader)), []byte(want)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		code, msg := http.StatusBadRequest, "invalid body"
		if errors.As(err, &mbe) {
			code, msg = http.StatusRequestEntityTooLarge, "request body too large"
		}
		http.Error(w, msg, code)
		return
	}
	body, err := decodeJSON(string(raw))
	if err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	key, ok := lookupPath(body, ep.DedupPath)
	if !ok {
		http.Error(w, "missing dedup key", http.StatusBadRequest)
		return
	}
	inserted, err := s.insert(ep.Name, key, string(raw))
	if err != nil {
		http.Error(w, "persist failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	if inserted {
		s.dispatch(ep, key, string(raw))
	}
}

// Replay 重新派发已持久化但尚未完成的回调事件。
func (s *Service) Replay() {
	events, err := s.listUnfinished()
	if err != nil {
		log.Printf("hook replay: %v", err)
		return
	}
	for _, ev := range events {
		if ep, ok := s.byName[ev[0]]; ok {
			s.dispatch(ep, ev[1], ev[2])
		}
	}
}

// dispatch 防重入地为单条回调事件启动异步流水线执行。
func (s *Service) dispatch(ep Endpoint, key, payload string) {
	id := ep.Name + "\x00" + key
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if _, loaded := s.inflight.LoadOrStore(id, struct{}{}); loaded {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer s.inflight.Delete(id)
		_ = s.setStatus(ep.Name, key, "processing")
		body, _ := decodeJSON(payload)
		err := s.cfg.Runner(s.ctx, ep.Pipeline, map[string]any{"raw": payload, "body": body, "dedup_key": key, "endpoint": ep.Name})
		status := "done"
		if err != nil {
			status = "failed"
			log.Printf("hook %s %s: pipeline failed", ep.Name, key)
		}
		_ = s.setStatus(ep.Name, key, status)
	}()
}

// Close 停止接收新请求、等待在途任务结束并关闭数据库。
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.reqs.Wait()
	s.wg.Wait()
	s.mu.Lock()
	db := s.db
	s.db = nil
	s.mu.Unlock()
	if db != nil {
		return db.Close()
	}
	return nil
}

// insert 幂等写入待处理事件，返回本次是否为首次插入。
func (s *Service) insert(endpoint, key, payload string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false, fmt.Errorf("hook store closed")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.Exec(`INSERT INTO hook_events(endpoint, dedup_key, payload, status, created_at, updated_at) VALUES(?,?,?,'pending',?,?) ON CONFLICT(endpoint, dedup_key) DO NOTHING`, endpoint, key, payload, now, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// setStatus 更新指定回调事件的处理状态与更新时间。
func (s *Service) setStatus(endpoint, key, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("hook store closed")
	}
	_, err := s.db.Exec(`UPDATE hook_events SET status=?, updated_at=? WHERE endpoint=? AND dedup_key=?`, status, time.Now().UTC().Format(time.RFC3339Nano), endpoint, key)
	return err
}

// listUnfinished 查询所有处于 pending、processing 或 failed 状态的事件。
func (s *Service) listUnfinished() ([][3]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("hook store closed")
	}
	rows, err := s.db.Query(`SELECT endpoint, dedup_key, payload FROM hook_events WHERE status IN ('pending','processing','failed')`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out [][3]string
	for rows.Next() {
		var ev [3]string
		if err := rows.Scan(&ev[0], &ev[1], &ev[2]); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// Count 返回已持久化的回调事件总数。
func (s *Service) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM hook_events`).Scan(&n)
	return n
}

// EventStatus 返回单个回调事件的当前处理状态。
func (s *Service) EventStatus(endpoint, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return "", fmt.Errorf("hook store closed")
	}
	var status string
	err := s.db.QueryRow(`SELECT status FROM hook_events WHERE endpoint=? AND dedup_key=?`, endpoint, key).Scan(&status)
	return status, err
}

// Insert 记录一条待处理回调事件，供重启恢复测试与宿主装配使用。
func (s *Service) Insert(endpoint, key, payload string) (bool, error) {
	return s.insert(endpoint, key, payload)
}

// decodeJSON 使用 UseNumber 解析 JSON 载荷以保留大整数精度。
func decodeJSON(raw string) (any, error) {
	var body any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	return body, nil
}

// lookupPath 按点分隔路径从 JSON 对象中提取非空字符串去重键。
func lookupPath(v any, path string) (string, bool) {
	cur := v
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		if cur, ok = m[part]; !ok {
			return "", false
		}
	}
	switch t := cur.(type) {
	case string:
		return t, t != ""
	case json.Number:
		return t.String(), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	default:
		return "", false
	}
}
