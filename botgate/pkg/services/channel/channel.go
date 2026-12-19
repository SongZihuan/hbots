package channel

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Message is a persistent notification stored in a target's Inbox.
type Message struct {
	ID        string         `json:"id"`
	TargetID  string         `json:"target_id"`
	Kind      string         `json:"kind"`
	Payload   map[string]any `json:"payload,omitempty"`
	Read      bool           `json:"read"`
	CreatedAt time.Time      `json:"created_at"`
}

// TargetResolver maps an inbound token to a subscription target ID for SSE streams.
type TargetResolver func(ctx context.Context, token string) (string, error)

// Service is a standalone messaging/inbox service backed by SQLite (inbox.db) and an
// in-memory SSE broadcast hub.
type Service struct {
	dbPath       string
	db           *sql.DB
	sseHub       *SSEHub
	sseKeepAlive time.Duration
}

// New creates a Channel Service storing messages in dbPath (default ./data/inbox.db).
func New(dbPath string) *Service {
	if dbPath == "" {
		dbPath = "./data/inbox.db"
	}
	return &Service{
		dbPath:       dbPath,
		sseHub:       NewSSEHub(),
		sseKeepAlive: 20 * time.Second,
	}
}

// SSEHub returns the in-process live SSE broadcast hub.
func (s *Service) SSEHub() *SSEHub { return s.sseHub }

// Open opens and migrates inbox.db if not already open.
func (s *Service) Open() error {
	if s.db != nil {
		return nil
	}
	if s.dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(s.dbPath), 0o755); err != nil {
			return fmt.Errorf("create inbox db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		return fmt.Errorf("open inbox sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return err
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS messages (
	id         TEXT PRIMARY KEY,
	agent_id   TEXT NOT NULL,
	kind       TEXT NOT NULL,
	payload    TEXT NOT NULL DEFAULT '{}',
	read       INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_agent_id ON messages(agent_id, id);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return err
	}
	s.db = db
	return nil
}

// Close closes inbox.db.
func (s *Service) Close() error {
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// Send persists a message to inbox.db and broadcasts it to any live SSE subscribers.
func (s *Service) Send(ctx context.Context, to, kind string, payload map[string]any) (*Message, error) {
	if to == "" {
		return nil, fmt.Errorf("channel.send requires 'to' target id")
	}
	if kind == "" {
		kind = "message"
	}
	if payload == nil {
		payload = map[string]any{}
	}
	now := time.Now().UTC()
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	msg := &Message{
		TargetID:  to,
		Kind:      kind,
		Payload:   payload,
		CreatedAt: now,
	}
	if s.db != nil {
		id, err := s.insertMessage(ctx, msg, string(payloadJSON))
		if err != nil {
			return nil, err
		}
		msg.ID = id
	} else {
		msg.ID = fmt.Sprintf("%d", now.UnixNano())
	}
	if s.sseHub != nil {
		s.sseHub.Broadcast(to, msg)
	}
	log.Printf("[channel.send -> %s] kind=%s id=%s", to, kind, msg.ID)
	return msg, nil
}

// insertMessage assigns a monotonically increasing numeric ID under BEGIN IMMEDIATE
// so concurrent writers sharing inbox.db cannot commit a smaller ID after a larger one.
func (s *Service) insertMessage(ctx context.Context, msg *Message, payloadJSON string) (string, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return "", err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	idNum := msg.CreatedAt.UnixNano()
	var lastID string
	err = conn.QueryRowContext(ctx, `SELECT id FROM messages ORDER BY id DESC LIMIT 1`).Scan(&lastID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		if lastNum, parseErr := strconv.ParseInt(lastID, 10, 64); parseErr == nil && lastNum >= idNum {
			idNum = lastNum + 1
		}
	}
	id := fmt.Sprintf("%d", idNum)
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO messages (id, agent_id, kind, payload, read, created_at)
		VALUES (?, ?, ?, ?, 0, ?)
	`, id, msg.TargetID, msg.Kind, payloadJSON, msg.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return "", err
	}
	committed = true
	return id, nil
}

// List returns persisted inbox messages for targetID.
func (s *Service) List(ctx context.Context, targetID, afterID string, limit int) ([]*Message, error) {
	if targetID == "" {
		return nil, gate.ErrUnauthorized
	}
	if limit <= 0 {
		limit = 50
	}
	query := `SELECT id, agent_id, kind, payload, read, created_at FROM messages WHERE agent_id = ?`
	args := []any{targetID}
	if afterID != "" {
		query += ` AND id > ?`
		args = append(args, afterID)
	}
	query += ` ORDER BY id ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	msgs := []*Message{}
	for rows.Next() {
		var (
			m           Message
			payloadJSON string
			readInt     int
			createdStr  string
		)
		if err := rows.Scan(&m.ID, &m.TargetID, &m.Kind, &payloadJSON, &readInt, &createdStr); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(payloadJSON), &m.Payload)
		m.Read = readInt != 0
		m.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		msgs = append(msgs, &m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return msgs, nil
}

// Notify broadcasts an already-persisted message to live SSE subscribers without writing to SQLite.
func (s *Service) Notify(msg *Message) {
	if msg == nil || msg.TargetID == "" || s.sseHub == nil {
		return
	}
	s.sseHub.Broadcast(msg.TargetID, msg)
}

// Handler returns an http.Handler exposing the channel service's HTTP & SSE endpoints:
//   - POST /messages (persist + broadcast)
//   - GET  /messages (query persisted messages)
//   - POST /notify   (broadcast-only push for an already-persisted message)
//   - GET  /sse      (live SSE subscription)
//
// Mount it under a prefix (e.g. `mux.Handle("/channel/", http.StripPrefix("/channel", svc.Handler(resolver)))`).
func (s *Service) Handler(resolver TargetResolver) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /messages", s.handleSend)
	mux.HandleFunc("GET /messages", s.handleList)
	mux.HandleFunc("POST /notify", s.handleNotify)
	mux.HandleFunc("GET /sse", func(w http.ResponseWriter, r *http.Request) {
		s.handleSSE(w, r, resolver)
	})
	return mux
}

func (s *Service) handleNotify(w http.ResponseWriter, r *http.Request) {
	var msg Message
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	if msg.TargetID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "target_id is required"})
		return
	}
	s.Notify(&msg)
	writeJSON(w, http.StatusOK, map[string]any{"notified": true, "id": msg.ID})
}

func (s *Service) handleSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		To      string         `json:"to"`
		Kind    string         `json:"kind"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	msg, err := s.Send(r.Context(), body.To, body.Kind, body.Payload)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message_id": msg.ID,
		"to":         msg.TargetID,
		"kind":       msg.Kind,
	})
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	targetID := q.Get("target_id")
	afterID := q.Get("after")
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	msgs, err := s.List(r.Context(), targetID, afterID, limit)
	if err != nil {
		if errors.Is(err, gate.ErrUnauthorized) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

func (s *Service) handleSSE(w http.ResponseWriter, r *http.Request, resolver TargetResolver) {
	token := extractToken(r)
	var (
		targetID string
		err      error
	)
	if resolver != nil {
		targetID, err = resolver(r.Context(), token)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, gate.ErrUnauthorized) {
				status = http.StatusUnauthorized
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
	} else {
		targetID = r.URL.Query().Get("target_id")
		if targetID == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": gate.ErrUnauthorized.Error()})
			return
		}
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, cancel := s.sseHub.Subscribe(targetID)
	defer cancel()

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"target_id\":%q}\n\n", targetID)
	flusher.Flush()

	keepAliveInterval := s.sseKeepAlive
	if keepAliveInterval <= 0 {
		keepAliveInterval = 20 * time.Second
	}
	keepAlive := time.NewTicker(keepAliveInterval)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case msg, open := <-ch:
			if !open {
				return
			}
			raw, _ := json.Marshal(msg)
			_, _ = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", msg.ID, msg.Kind, string(raw))
			flusher.Flush()
		}
	}
}

func extractToken(r *http.Request) string {
	hdr := r.Header.Get("Authorization")
	if tok := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer")); tok != "" {
		return tok
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// SSEHub manages live SSE subscribers per target ID.
type SSEHub struct {
	mu   sync.RWMutex
	subs map[string]map[chan *Message]struct{}
}

// NewSSEHub constructs an empty SSEHub.
func NewSSEHub() *SSEHub {
	return &SSEHub{
		subs: make(map[string]map[chan *Message]struct{}),
	}
}

// Broadcast delivers msg to all active subscribers of agentID without blocking.
func (h *SSEHub) Broadcast(agentID string, msg *Message) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[agentID] {
		select {
		case ch <- msg:
		default:
		}
	}
}

// Subscribe registers a subscriber channel for agentID and returns a cancel function.
func (h *SSEHub) Subscribe(agentID string) (<-chan *Message, func()) {
	ch := make(chan *Message, 16)
	h.mu.Lock()
	if h.subs[agentID] == nil {
		h.subs[agentID] = make(map[chan *Message]struct{})
	}
	h.subs[agentID][ch] = struct{}{}
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		if set := h.subs[agentID]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, agentID)
			}
		}
		h.mu.Unlock()
		close(ch)
	}
	return ch, cancel
}

// SSEEvent represents a single parsed event received from GET /sse.
type SSEEvent struct {
	ID    string
	Event string
	Data  string
}

// Client is an HTTP/SSE client for a remote Channel Service endpoint (e.g. http://127.0.0.1:8081/channel).
type Client struct {
	baseURL    string
	httpClient *http.Client
}

// NewClient constructs a Channel HTTP/SSE client targeting baseURL.
func NewClient(baseURL string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: hc,
	}
}

// Notify pushes an already-persisted message to POST <baseURL>/notify for live SSE broadcast.
func (c *Client) Notify(ctx context.Context, msg *Message) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/notify", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("channel notify returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// Send posts a message to POST <baseURL>/messages.
func (c *Client) Send(ctx context.Context, to, kind string, payload map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(map[string]any{
		"to":      to,
		"kind":    kind,
		"payload": payload,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("channel service returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// List fetches messages from GET <baseURL>/messages.
func (c *Client) List(ctx context.Context, targetID, afterID string, limit int) ([]*Message, error) {
	q := url.Values{}
	q.Set("target_id", targetID)
	if afterID != "" {
		q.Set("after", afterID)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/messages?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, gate.ErrUnauthorized
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("channel service returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var res struct {
		Messages []*Message `json:"messages"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	if res.Messages == nil {
		return []*Message{}, nil
	}
	return res.Messages, nil
}

// Watch subscribes to GET <baseURL>/sse and invokes onEvent for each SSE frame until
// ctx is cancelled or the stream closes.
func (c *Client) Watch(ctx context.Context, token string, onEvent func(SSEEvent) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/sse", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// Use a client without a short Timeout so the SSE stream stays open indefinitely.
	streamClient := &http.Client{Transport: c.httpClient.Transport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("sse stream returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var (
		cur       SSEEvent
		dataLines []string
	)
	flush := func() error {
		if cur.ID == "" && cur.Event == "" && len(dataLines) == 0 {
			return nil
		}
		cur.Data = strings.Join(dataLines, "\n")
		ev := cur
		cur = SSEEvent{}
		dataLines = nil
		if onEvent != nil {
			return onEvent(ev)
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			// Comment / keepalive ping.
			continue
		}
		field, val, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		val = strings.TrimPrefix(val, " ")
		switch field {
		case "id":
			cur.ID = val
		case "event":
			cur.Event = val
		case "data":
			dataLines = append(dataLines, val)
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return flush()
}
