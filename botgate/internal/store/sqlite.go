package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/internal/core"
)

// SQLiteStore implements core.Store backed by a WAL-mode SQLite database.
// Core owns ONLY 1 table: `runs`. Identities/auth belong to plugins/auth,
// works to plugins/work, messages to plugins/channel, KV to plugins/kv, and cron to plugins/cron.
type SQLiteStore struct {
	db *sql.DB
}

// OpenSQLite opens (or creates) the SQLite database at path and initializes the schema.
func OpenSQLite(path string) (*SQLiteStore, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &SQLiteStore{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database connection.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS runs (
	id            TEXT PRIMARY KEY,
	pipeline_name TEXT NOT NULL,
	actor_id      TEXT NOT NULL DEFAULT '',
	inputs        TEXT NOT NULL DEFAULT '{}',
	status        TEXT NOT NULL,
	error         TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	// Idempotent column migration for databases created with legacy runs schema.
	_, _ = s.db.Exec(`ALTER TABLE runs ADD COLUMN actor_id TEXT NOT NULL DEFAULT ''`)
	return nil
}

func (s *SQLiteStore) CreateRun(ctx context.Context, run *core.Run) error {
	inputsJSON, err := json.Marshal(nonNilAnyMap(run.Inputs))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO runs (id, pipeline_name, actor_id, inputs, status, error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, run.ID, run.PipelineName, run.ActorID, string(inputsJSON),
		string(run.Status), run.Error, run.CreatedAt.Format(time.RFC3339Nano), run.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetRun(ctx context.Context, id string) (*core.Run, error) {
	var (
		r          core.Run
		inputsJSON string
		statusStr  string
		createdStr string
		updatedStr string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, pipeline_name, actor_id, inputs, status, error, created_at, updated_at
		FROM runs WHERE id = ?`, id).Scan(
		&r.ID, &r.PipelineName, &r.ActorID, &inputsJSON, &statusStr, &r.Error, &createdStr, &updatedStr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.ErrNotFound
		}
		return nil, err
	}
	r.Status = core.RunStatus(statusStr)
	_ = json.Unmarshal([]byte(inputsJSON), &r.Inputs)
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return &r, nil
}

func (s *SQLiteStore) UpdateRunStatus(ctx context.Context, id string, status core.RunStatus, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runs SET status = ?, error = ?, updated_at = ? WHERE id = ?
	`, string(status), errMsg, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *SQLiteStore) UpdateRunActorID(ctx context.Context, id string, actorID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runs SET actor_id = ?, updated_at = ? WHERE id = ?
	`, actorID, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func nonNilAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
