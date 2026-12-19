package kvbinding

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Binding is a general-purpose SQLite-backed KV store connector (kv.db).
// It exposes primitive `kv.get`, `kv.set`, and `kv.delete` actions so Starlark workflows
// can implement deduplication, cursors, idempotency keys, or state without custom Go plugins.
type Binding struct {
	dbPath string
	db     *sql.DB
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds configuration for the KV plugin.
type Config struct {
	DBPath string `koanf:"db_path" json:"db_path" yaml:"db_path"`
}

// DefaultConfig returns the default KV plugin configuration.
func DefaultConfig() Config {
	return Config{
		DBPath: "./data/kv.db",
	}
}

// Validate checks KV plugin configuration invariants.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}

func New(dbPath string) *Binding {
	return NewWithConfig(Config{DBPath: dbPath})
}

// NewWithConfig creates a KV Binding from Config.
func NewWithConfig(cfg Config) *Binding {
	if cfg.DBPath == "" {
		cfg.DBPath = "./data/kv.db"
	}
	return &Binding{dbPath: cfg.DBPath}
}

func (b *Binding) Name() string { return "kv" }

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.openDB(); err != nil {
		return err
	}
	r.RegisterStep(&executor{db: b.db, stepType: "kv.get"})
	r.RegisterStep(&executor{db: b.db, stepType: "kv.set"})
	r.RegisterStep(&executor{db: b.db, stepType: "kv.delete"})
	r.AddBackground("kv-db-lifecycle", func(ctx context.Context, _ plugin.Host) error {
		<-ctx.Done()
		if b.db != nil {
			_ = b.db.Close()
		}
		return nil
	})
	return nil
}

func (b *Binding) openDB() error {
	if b.dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(b.dbPath), 0o755); err != nil {
			return fmt.Errorf("create kv db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", b.dbPath)
	if err != nil {
		return fmt.Errorf("open kv sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return err
		}
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS kv_entries (
			key        TEXT PRIMARY KEY,
			value      TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
	`); err != nil {
		_ = db.Close()
		return err
	}
	b.db = db
	return nil
}

type executor struct {
	db       *sql.DB
	stepType string
}

func (e *executor) Type() string { return e.stepType }

func (e *executor) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{
		ReadOnly: e.stepType == "kv.get",
		Modes:    plugin.StepBoth,
	}
}

func (e *executor) Execute(ctx context.Context, step gate.StepSpec, _ *plugin.StepState) (map[string]any, error) {
	key, _ := step.Config["key"].(string)
	if key == "" {
		return nil, fmt.Errorf("%s requires 'key'", e.stepType)
	}

	switch e.stepType {
	case "kv.get":
		var val string
		err := e.db.QueryRowContext(ctx, `SELECT value FROM kv_entries WHERE key = ?`, key).Scan(&val)
		if errors.Is(err, sql.ErrNoRows) {
			return map[string]any{"key": key, "found": false, "value": nil}, nil
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"key": key, "found": true, "value": val}, nil

	case "kv.set":
		val := fmt.Sprint(step.Config["value"])
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := e.db.ExecContext(ctx, `
			INSERT INTO kv_entries (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
		`, key, val, now); err != nil {
			return nil, err
		}
		return map[string]any{"key": key, "value": val, "ok": true}, nil

	case "kv.delete":
		if _, err := e.db.ExecContext(ctx, `DELETE FROM kv_entries WHERE key = ?`, key); err != nil {
			return nil, err
		}
		return map[string]any{"key": key, "deleted": true}, nil

	default:
		return nil, fmt.Errorf("unknown kv action %q", e.stepType)
	}
}
