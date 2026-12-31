// Package inbound serves unauthenticated inbound webhook callbacks.
package inbound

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

	"github.com/SongZihuan/hbots/botgate"
	_ "modernc.org/sqlite"
)

// Endpoint binds a callback name to secret header, secret name, dedup path, and pipeline.
type Endpoint struct{ Name, SecretHeader, SecretName, DedupPath, Pipeline string }

// SecretLookup reads a stored validation secret by name.
type SecretLookup interface {
	Get(context.Context, string) (string, error)
}

// Gate executes the configured pipeline without attaching a user identity.
type Gate interface {
	Command(context.Context, botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
	Query(context.Context, botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
}

// Store persists inbound events for deduplication and restart recovery.
type Store struct {
	mu sync.Mutex
	db *sql.DB
}

// Handler accepts inbound webhook requests.
type Handler struct {
	store    *Store
	byName   map[string]Endpoint
	secrets  SecretLookup
	gate     Gate
	maxBody  int64
	mux      *http.ServeMux
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	reqs     sync.WaitGroup
	inflight sync.Map
	mu       sync.Mutex
	closed   bool
}

// Open creates or opens the inbound event database.

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS inbound_events (endpoint TEXT NOT NULL, dedup_key TEXT NOT NULL, payload TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (endpoint, dedup_key))`); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return &Store{db: db}, nil
}

func (s *Store) withDB(fn func(*sql.DB) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("inbound store closed")
	}
	return fn(s.db)
}

// Insert records a new event. inserted is false when the dedup key already exists.

func (s *Store) Insert(endpoint, key, payload string) (bool, error) {
	var inserted bool
	err := s.withDB(func(db *sql.DB) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		res, err := db.Exec(`INSERT INTO inbound_events(endpoint, dedup_key, payload, status, created_at, updated_at) VALUES(?,?,?,'pending',?,?) ON CONFLICT(endpoint, dedup_key) DO NOTHING`, endpoint, key, payload, now, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		inserted = n == 1
		return err
	})
	return inserted, err
}

func (s *Store) setStatus(endpoint, key, status string) error {
	return s.withDB(func(db *sql.DB) error {
		_, err := db.Exec(`UPDATE inbound_events SET status=?, updated_at=? WHERE endpoint=? AND dedup_key=?`, status, time.Now().UTC().Format(time.RFC3339Nano), endpoint, key)
		return err
	})
}

func (s *Store) listUnfinished() ([][3]string, error) {
	var out [][3]string
	err := s.withDB(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT endpoint, dedup_key, payload FROM inbound_events WHERE status IN ('pending','processing','failed')`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var ev [3]string
			if err := rows.Scan(&ev[0], &ev[1], &ev[2]); err != nil {
				return err
			}
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}

// Count returns the number of persisted events.

func (s *Store) Count() int {
	var n int
	_ = s.withDB(func(db *sql.DB) error { return db.QueryRow(`SELECT COUNT(*) FROM inbound_events`).Scan(&n) })
	return n
}

// Status returns the processing status of one event.

func (s *Store) Status(endpoint, key string) (string, error) {
	var status string
	err := s.withDB(func(db *sql.DB) error {
		return db.QueryRow(`SELECT status FROM inbound_events WHERE endpoint=? AND dedup_key=?`, endpoint, key).Scan(&status)
	})
	return status, err
}

// Close closes the database.

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// NewHandler builds an inbound webhook handler.

func NewHandler(store *Store, endpoints []Endpoint, secrets SecretLookup, gate Gate, maxBody int64) *Handler {
	if maxBody <= 0 {
		maxBody = 1 << 20
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Handler{store: store, byName: map[string]Endpoint{}, secrets: secrets, gate: gate, maxBody: maxBody, mux: http.NewServeMux(), ctx: ctx, cancel: cancel}
	for _, ep := range endpoints {
		h.byName[ep.Name] = ep
	}
	h.mux.HandleFunc("POST /v1/hooks/{name}", h.handle)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	h.reqs.Add(1)
	h.mu.Unlock()
	defer h.reqs.Done()
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) handle(w http.ResponseWriter, r *http.Request) {
	ep, ok := h.byName[r.PathValue("name")]
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	want, err := h.secrets.Get(r.Context(), ep.SecretName)
	if err != nil || want == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(ep.SecretHeader)), []byte(want)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBody))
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
	inserted, err := h.store.Insert(ep.Name, key, string(raw))
	if err != nil {
		http.Error(w, "persist failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	if inserted {
		h.dispatch(ep, key, string(raw))
	}
}

// Replay reprocesses events that were persisted but not finished.

func (h *Handler) Replay() {
	events, err := h.store.listUnfinished()
	if err != nil {
		log.Printf("inbound replay: %v", err)
		return
	}
	for _, ev := range events {
		if ep, ok := h.byName[ev[0]]; ok {
			h.dispatch(ep, ev[1], ev[2])
		}
	}
}

func (h *Handler) dispatch(ep Endpoint, key, payload string) {
	id := ep.Name + "\x00" + key
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if _, loaded := h.inflight.LoadOrStore(id, struct{}{}); loaded {
		h.mu.Unlock()
		return
	}
	h.wg.Add(1)
	h.mu.Unlock()
	go func() {
		defer h.wg.Done()
		defer h.inflight.Delete(id)
		_ = h.store.setStatus(ep.Name, key, "processing")
		body, _ := decodeJSON(payload)
		req := botgate.ExecuteRequest{PipelineName: ep.Pipeline, Inputs: map[string]any{"raw": payload, "body": body, "dedup_key": key, "endpoint": ep.Name}}
		_, err := h.gate.Command(h.ctx, req)
		if errors.Is(err, botgate.ErrInvalidKind) {
			_, err = h.gate.Query(h.ctx, req)
		}
		status := "done"
		if err != nil {
			status = "failed"
			log.Printf("inbound %s %s: pipeline failed", ep.Name, key)
		}
		_ = h.store.setStatus(ep.Name, key, status)
	}()
}

// Close stops background processing.

func (h *Handler) Close() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.cancel()
	h.reqs.Wait()
	h.wg.Wait()
}

func decodeJSON(raw string) (any, error) {
	var body any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	return body, nil
}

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
