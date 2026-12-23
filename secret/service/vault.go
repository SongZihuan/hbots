package service

import (
	"context"
	"crypto/ecdh"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
)

type Service struct {
	mu     sync.Mutex
	path   string
	db     *sql.DB
	master []byte
	priv   *ecdh.PrivateKey
	items  map[string]string
}

func (s *Service) PublicKey() []byte { return append([]byte(nil), s.priv.PublicKey().Bytes()...) }

func (s *Service) Set(name, value string) error {
	if name = strings.TrimSpace(name); name == "" {
		return fmt.Errorf("secret name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return err
	}
	if err := s.put(name, value); err != nil {
		return err
	}
	s.items[name] = value
	return chmodStore(s.path)
}

func (s *Service) SetSealed(name string, sealed []byte) error {
	plain, err := unseal(s.priv, sealed)
	if err != nil {
		return err
	}
	return s.Set(name, plain)
}

func (s *Service) Delete(name string) error {
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM secrets WHERE name = ?`, name); err != nil {
		return err
	}
	delete(s.items, name)
	return chmodStore(s.path)
}

func (s *Service) ListNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reload()
	}
	names := make([]string, 0, len(s.items))
	for name := range s.items {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s *Service) Has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reload()
	}
	_, ok := s.items[strings.TrimSpace(name)]
	return ok
}

func (s *Service) Handle(name string) Handle { return Handle{name: strings.TrimSpace(name)} }
func (s *Service) Resolver() Resolver        { return Resolver{store: s} }

type Handle struct{ name string }

func (h Handle) placeholder() string          { return "<secret:" + h.name + ">" }
func (h Handle) String() string               { return h.placeholder() }
func (h Handle) GoString() string             { return h.placeholder() }
func (h Handle) MarshalJSON() ([]byte, error) { return json.Marshal(h.placeholder()) }
func (h Handle) MarshalText() ([]byte, error) { return []byte(h.placeholder()), nil }

type Resolver struct{ store *Service }

func (r Resolver) Get(_ context.Context, key string) (string, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if r.store.db != nil {
		if err := r.store.reload(); err != nil {
			return "", err
		}
	}
	value, ok := r.store.items[strings.TrimSpace(key)]
	if !ok {
		return "", fmt.Errorf("secret %q not found", key)
	}
	return value, nil
}
