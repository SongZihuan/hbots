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
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
	storeFileMode  = 0o600
	eventApproved  = "ticket.approved"
	eventRejected  = "ticket.rejected"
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
	ID           string         `json:"id"`
	ApproverRole string         `json:"approver_role"`
	Summary      string         `json:"summary"`
	Snapshot     map[string]any `json:"snapshot"`
	Status       string         `json:"status"`
	DecidedBy    string         `json:"decided_by"`
	DecisionNote string         `json:"decision_note"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

type diskState struct {
	Tickets []Ticket `json:"tickets"`
}

// Service stores tickets in an atomic JSON file and emits decision events.
type Service struct {
	path   string
	events EventSink
	mu     sync.RWMutex
	state  diskState
}

// Open loads or creates the ticket store at cfg.DBPath.
func Open(cfg Config, events EventSink) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	state, err := loadState(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	return &Service{path: cfg.DBPath, events: events, state: state}, nil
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
	now := time.Now().UTC()
	item := Ticket{
		ID: id, ApproverRole: approverRole, Summary: strings.TrimSpace(summary),
		Snapshot: snap, Status: StatusPending, CreatedAt: now, UpdatedAt: now,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneState(s.state)
	next.Tickets = append(next.Tickets, item)
	if err := s.commitLocked(next); err != nil {
		return nil, err
	}
	out := cloneTicket(item)
	return &out, nil
}

// Get returns a copy of the ticket identified by id.
func (s *Service) Get(id string) (*Ticket, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i := s.indexLocked(id)
	if i < 0 {
		return nil, fmt.Errorf("ticket not found")
	}
	out := cloneTicket(s.state.Tickets[i])
	return &out, nil
}

// List returns tickets filtered by status and/or approver role. Empty filters match all.
func (s *Service) List(status, approverRole string) ([]Ticket, error) {
	status, approverRole = strings.TrimSpace(status), strings.TrimSpace(approverRole)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Ticket, 0, len(s.state.Tickets))
	for _, item := range s.state.Tickets {
		if status != "" && item.Status != status {
			continue
		}
		if approverRole != "" && item.ApproverRole != approverRole {
			continue
		}
		out = append(out, cloneTicket(item))
	}
	return out, nil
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
	i := s.indexLocked(ticketID)
	if i < 0 {
		s.mu.Unlock()
		return nil, fmt.Errorf("ticket not found")
	}
	current := s.state.Tickets[i]
	if current.Status != StatusPending {
		s.mu.Unlock()
		return nil, fmt.Errorf("ticket is not pending")
	}
	if !hasRole(actorRoles, current.ApproverRole) {
		s.mu.Unlock()
		return nil, fmt.Errorf("actor role does not match approver_role")
	}
	nextItem := cloneTicket(current)
	nextItem.Status = status
	nextItem.DecidedBy = actorID
	nextItem.DecisionNote = note
	nextItem.UpdatedAt = time.Now().UTC()
	next := cloneState(s.state)
	next.Tickets[i] = nextItem
	if err := s.commitLocked(next); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneTicket(nextItem)
	s.mu.Unlock()
	if s.events != nil {
		if err := s.events.Publish(ctx, event, out.ID, eventPayload(out)); err != nil {
			return &out, err
		}
	}
	return &out, nil
}

func (s *Service) commitLocked(next diskState) error {
	if err := saveState(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *Service) indexLocked(id string) int {
	for i, item := range s.state.Tickets {
		if item.ID == id {
			return i
		}
	}
	return -1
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
	return map[string]any{
		"ticket_id":     item.ID,
		"status":        item.Status,
		"decided_by":    item.DecidedBy,
		"decision_note": item.DecisionNote,
		"snapshot":      mustCloneMap(item.Snapshot),
	}
}

func cloneTicket(item Ticket) Ticket {
	item.Snapshot = mustCloneMap(item.Snapshot)
	return item
}

func cloneState(state diskState) diskState {
	out := diskState{Tickets: make([]Ticket, len(state.Tickets))}
	for i, item := range state.Tickets {
		out.Tickets[i] = cloneTicket(item)
	}
	return out
}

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

func loadState(path string) (diskState, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return diskState{Tickets: []Ticket{}}, nil
	}
	if err != nil {
		return diskState{}, err
	}
	var state diskState
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&state); err != nil {
		return diskState{}, err
	}
	if state.Tickets == nil {
		state.Tickets = []Ticket{}
	}
	return state, nil
}

func saveState(path string, state diskState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, storeFileMode); err != nil {
		return err
	}
	err = os.Chmod(tmp, storeFileMode)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
