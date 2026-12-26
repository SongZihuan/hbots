package service

import (
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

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
		oauthNow: cfg.Now,
		grantTTL: DefaultOAuthGrantTTL,
	}, nil
}

// Close releases the SQLite connection, WAL lock files, and in-memory grant codes.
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

func (s *Service) InitFirstAdmin(name string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	if len(s.state.Users) > 0 {
		return nil, fmt.Errorf("auth store already initialized")
	}
	return s.createUserLocked(name, []string{RoleAdmin}, true)
}

func (s *Service) CreateUser(name string, roles []string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	return s.createUserLocked(name, roles, len(s.state.Users) == 0)
}

func (s *Service) RenameUser(id, name string) (*User, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("name is required")
	}
	return s.updateUser(id, func(u *User) error { u.Name = name; return nil })
}

func (s *Service) SetRoles(id string, roles []string) (*User, error) {
	norm, err := normalizeRoles(roles)
	if err != nil {
		return nil, err
	}
	return s.updateUser(id, func(u *User) error {
		if lastActiveAdmin(s, u) && !slices.Contains(norm, RoleAdmin) {
			return fmt.Errorf("cannot demote the last active admin")
		}
		u.Roles = norm
		return nil
	})
}

func (s *Service) FreezeUser(id string) (*User, error) {
	return s.updateUser(id, func(u *User) error {
		if lastActiveAdmin(s, u) {
			return fmt.Errorf("cannot freeze the last active admin")
		}
		u.Status = StatusFrozen
		return nil
	})
}

func (s *Service) UnfreezeUser(id string) (*User, error) {
	return s.updateUser(id, func(u *User) error { u.Status = StatusActive; return nil })
}

// ListUsers returns a snapshot of stored identities without token material.
func (s *Service) ListUsers() ([]User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	out := make([]User, len(s.state.Users))
	for i, user := range s.state.Users {
		out[i] = cloneUser(user)
	}
	return out, nil
}

func (s *Service) createUserLocked(name string, roles []string, forceAdmin bool) (*User, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if forceAdmin {
		roles = append(append([]string{}, roles...), RoleAdmin)
	}
	norm, err := normalizeRoles(roles)
	id, idErr := randomHex(8)
	if err != nil || idErr != nil {
		return nil, fmt.Errorf("create user")
	}
	now := time.Now().UTC()
	user := User{ID: id, Name: name, Status: StatusActive, Roles: norm, CreatedAt: now, UpdatedAt: now}
	out := cloneUser(user)
	return &out, s.commitLocked(func() { s.state.Users = append(s.state.Users, user) })
}

func (s *Service) updateUser(id string, fn func(*User) error) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	i := s.userIndex(id)
	if i < 0 {
		return nil, fmt.Errorf("user not found")
	}
	next := cloneUser(s.state.Users[i])
	if err := fn(&next); err != nil {
		return nil, err
	}
	next.UpdatedAt = time.Now().UTC()
	out := cloneUser(next)
	return &out, s.commitLocked(func() { s.state.Users[i] = next })
}

func (s *Service) userIndex(id string) int {
	return slices.IndexFunc(s.state.Users, func(u User) bool { return u.ID == id })
}

func lastActiveAdmin(s *Service, u *User) bool {
	if u.Status != StatusActive || !slices.Contains(u.Roles, RoleAdmin) {
		return false
	}
	n := 0
	for _, user := range s.state.Users {
		if user.Status == StatusActive && slices.Contains(user.Roles, RoleAdmin) {
			n++
		}
	}
	return n == 1
}

func (s *Service) reloadLocked() error {
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	state, err := loadState(s.db)
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

func (s *Service) commitLocked(apply func()) error {
	if s.db == nil {
		return fmt.Errorf("auth store is closed")
	}
	prev := cloneState(s.state)
	apply()
	err := saveState(s.db, s.path, s.state)
	if err != nil {
		s.state = prev
	}
	return err
}

func normalizeRoles(roles []string) ([]string, error) {
	seen, out := map[string]struct{}{}, make([]string, 0, len(roles))
	for _, role := range roles {
		if role = strings.TrimSpace(role); role == "" {
			return nil, fmt.Errorf("role must not be empty")
		}
		if _, ok := seen[role]; !ok {
			seen[role], out = struct{}{}, append(out, role)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("roles must not be empty")
	}
	sort.Strings(out)
	return out, nil
}

func cloneUser(user User) User {
	user.Roles = append([]string{}, user.Roles...)
	return user
}

func cloneState(state diskState) diskState {
	return diskState{Users: append([]User{}, state.Users...), Tokens: append([]storedToken{}, state.Tokens...)}
}
