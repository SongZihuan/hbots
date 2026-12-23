package service

import (
	"crypto/ecdh"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// New opens the encrypted secret store.
func New(cfg Config) (*Service, error) { return Open(cfg) }

// Open opens the encrypted secret store.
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

func (s *Service) reload() error {
	if s.db == nil {
		return fmt.Errorf("secret store is closed")
	}
	rows, err := s.db.Query(`SELECT name, nonce, ciphertext FROM secrets`)
	if err != nil {
		return err
	}
	items := map[string]string{}
	for rows.Next() {
		var name string
		var nonce, ciphertext []byte
		if err := rows.Scan(&name, &nonce, &ciphertext); err != nil {
			_ = rows.Close()
			return err
		}
		plain, err := gcmOpen(s.master, nonce, ciphertext, []byte(name))
		if err != nil {
			_ = rows.Close()
			return err
		}
		items[name] = string(plain)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	s.items = items
	return nil
}

func (s *Service) put(name, value string) error {
	nonce, ct, err := gcmSeal(s.master, []byte(value), []byte(name))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO secrets(name, nonce, ciphertext) VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET nonce = excluded.nonce, ciphertext = excluded.ciphertext`, name, nonce, ct)
	return err
}

func (s *Service) ready() error {
	if s.db == nil {
		return fmt.Errorf("secret store is closed")
	}
	return nil
}

func chmodStore(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, filePerm); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
