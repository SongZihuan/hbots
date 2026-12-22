// Package ticket is the generic approval ticket state machine.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems.
package ticket

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	StatusPending, StatusApproved, StatusRejected = "pending", "approved", "rejected"
	eventApproved, eventRejected, timeLayout      = "ticket.approved", "ticket.rejected", "2006-01-02T15:04:05.000000000Z"
	selectTicket                                  = `SELECT id, approver_role, summary, snapshot, status, decided_by, decision_note, created_at, updated_at FROM tickets`
)

// Config is the pure Go configuration for the ticket subsystem.
type Config struct{ DBPath string }

// Validate checks ticket configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}

// EventSink publishes a standard ticket event using only standard library types.
// The signature is compatible with botgate/pkg/plugin.EventSink.
type EventSink interface {
	Publish(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// Ticket is a generic approval record. ID and Snapshot are immutable after create.
type Ticket struct {
	ID, ApproverRole, Summary, Status, DecidedBy, DecisionNote string
	Snapshot                                                   map[string]any
	CreatedAt, UpdatedAt                                       time.Time
}

// Service stores tickets in SQLite and emits decision events.
type Service struct {
	db     *sql.DB
	events EventSink
	mu     sync.Mutex
}

// Open opens or creates the SQLite ticket store at cfg.DBPath.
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

func prepareStoreFile(path string) error {
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	} else if !os.IsExist(err) {
		return err
	} else if info, statErr := os.Stat(path); statErr != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("db_path is not a file")
	}
	return os.Chmod(path, 0o600)
}

func restrictStorePerms(path string) {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(name, 0o600)
	}
}

// Close releases the SQLite handle.
func (s *Service) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Create records a pending ticket with an isolated copy of snapshot.
func (s *Service) Create(approverRole, summary string, snapshot map[string]any) (*Ticket, error) {
	if approverRole = strings.TrimSpace(approverRole); approverRole == "" {
		return nil, fmt.Errorf("approver_role is required")
	}
	id, err := randomHex(8)
	if err != nil {
		return nil, fmt.Errorf("create ticket")
	}
	snap, err := cloneMap(snapshot)
	if err != nil {
		return nil, fmt.Errorf("snapshot is not serializable")
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("snapshot is not serializable")
	}
	now := time.Now().UTC()
	item := Ticket{ID: id, ApproverRole: approverRole, Summary: strings.TrimSpace(summary), Snapshot: snap, Status: StatusPending, CreatedAt: now, UpdatedAt: now}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`INSERT INTO tickets(id, approver_role, summary, snapshot, status, decided_by, decision_note, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		item.ID, item.ApproverRole, item.Summary, string(raw), item.Status, "", "", now.Format(timeLayout), now.Format(timeLayout)); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := cloneTicket(item)
	return &out, nil
}

// Get returns a copy of the ticket identified by id.
func (s *Service) Get(id string) (*Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, err := scanTicket(s.db.QueryRow(selectTicket+` WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("ticket not found")
	}
	if err != nil {
		return nil, err
	}
	out := cloneTicket(item)
	return &out, nil
}

// List returns tickets filtered by status and/or approver role. Empty filters match all.
func (s *Service) List(status, approverRole string) ([]Ticket, error) {
	status, approverRole = strings.TrimSpace(status), strings.TrimSpace(approverRole)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(selectTicket+` WHERE (? = '' OR status = ?) AND (? = '' OR approver_role = ?) ORDER BY created_at, id`, status, status, approverRole, approverRole)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Ticket, 0)
	for rows.Next() {
		item, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cloneTicket(item))
	}
	return out, rows.Err()
}

// Approve marks a pending ticket approved and publishes ticket.approved.
func (s *Service) Approve(ctx context.Context, ticketID, actorID string, actorRoles []string, note string) (*Ticket, error) {
	return s.decide(ctx, ticketID, actorID, actorRoles, note, StatusApproved, eventApproved)
}

// Reject marks a pending ticket rejected and publishes ticket.rejected.
func (s *Service) Reject(ctx context.Context, ticketID, actorID string, actorRoles []string, note string) (*Ticket, error) {
	return s.decide(ctx, ticketID, actorID, actorRoles, note, StatusRejected, eventRejected)
}

func (s *Service) decide(ctx context.Context, ticketID, actorID string, actorRoles []string, note, status, event string) (*Ticket, error) {
	if actorID = strings.TrimSpace(actorID); actorID == "" {
		return nil, fmt.Errorf("actor_id is required")
	}
	s.mu.Lock()
	tx, err := s.db.Begin()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	abort := func(err error) (*Ticket, error) {
		_ = tx.Rollback()
		s.mu.Unlock()
		return nil, err
	}
	item, err := scanTicket(tx.QueryRow(selectTicket+` WHERE id = ?`, ticketID))
	if err == sql.ErrNoRows {
		return abort(fmt.Errorf("ticket not found"))
	}
	if err != nil {
		return abort(err)
	}
	if item.Status != StatusPending {
		return abort(fmt.Errorf("ticket is not pending"))
	}
	if !hasRole(actorRoles, item.ApproverRole) {
		return abort(fmt.Errorf("actor role does not match approver_role"))
	}
	now := time.Now().UTC()
	res, err := tx.Exec(`UPDATE tickets SET status=?, decided_by=?, decision_note=?, updated_at=? WHERE id=? AND status=?`, status, actorID, note, now.Format(timeLayout), ticketID, StatusPending)
	if err != nil {
		return abort(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return abort(fmt.Errorf("ticket is not pending"))
	}
	if _, err := tx.Exec(`INSERT INTO ticket_events(ticket_id, name, actor_id, note, created_at) VALUES(?,?,?,?,?)`, ticketID, event, actorID, note, now.Format(timeLayout)); err != nil {
		return abort(err)
	}
	if err := tx.Commit(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	item.Status, item.DecidedBy, item.DecisionNote, item.UpdatedAt = status, actorID, note, now
	out := cloneTicket(item)
	s.mu.Unlock()
	if s.events != nil {
		if err := s.events.Publish(ctx, event, out.ID, eventPayload(out)); err != nil {
			return &out, err
		}
	}
	return &out, nil
}

type rowScanner interface{ Scan(dest ...any) error }

func scanTicket(row rowScanner) (Ticket, error) {
	var item Ticket
	var snap, created, updated string
	if err := row.Scan(&item.ID, &item.ApproverRole, &item.Summary, &snap, &item.Status, &item.DecidedBy, &item.DecisionNote, &created, &updated); err != nil {
		return Ticket{}, err
	}
	decoded, err := decodeMap([]byte(snap))
	if err != nil {
		return Ticket{}, err
	}
	item.Snapshot = decoded
	item.CreatedAt, err = time.Parse(timeLayout, created)
	if err != nil {
		return Ticket{}, err
	}
	item.UpdatedAt, err = time.Parse(timeLayout, updated)
	return item, err
}

func hasRole(roles []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, role := range roles {
		if strings.TrimSpace(role) == want {
			return true
		}
	}
	return false
}

func eventPayload(item Ticket) map[string]any {
	return map[string]any{"ticket_id": item.ID, "status": item.Status, "decided_by": item.DecidedBy, "decision_note": item.DecisionNote, "snapshot": mustCloneMap(item.Snapshot)}
}

func cloneTicket(item Ticket) Ticket { item.Snapshot = mustCloneMap(item.Snapshot); return item }

func cloneMap(in map[string]any) (map[string]any, error) {
	if in == nil {
		return map[string]any{}, nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return decodeMap(raw)
}

func mustCloneMap(in map[string]any) map[string]any {
	out, err := cloneMap(in)
	if err != nil {
		return map[string]any{}
	}
	return out
}

func decodeMap(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if out == nil {
		return map[string]any{}, nil
	}
	return out, nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	_, err := rand.Read(buf)
	return hex.EncodeToString(buf), err
}
