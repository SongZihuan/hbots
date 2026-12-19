package cronbinding

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Schedule is owned strictly by the cron Binding (Core has zero knowledge of schedules).
type Schedule struct {
	ID           string            `json:"id"`
	Owner        string            `json:"owner,omitempty"`
	PipelineName string            `json:"pipeline_name"`
	CronExpr     string            `json:"cron_expr"`
	Inputs       map[string]any    `json:"inputs,omitempty"`
	Secrets      map[string]string `json:"-"`
	Enabled      bool              `json:"enabled"`
	CreatedAt    time.Time         `json:"created_at"`
}

// Binding is a self-contained CF-Workers-style Cron plugin.
// It owns its own SQLite database (cron.db), registers `cron.create`/`cron.list`/`cron.delete`
// steps & pipelines, and fires scheduled runs in-process via gate.Gate.Command().
type Binding struct {
	dbPath       string
	syncInterval time.Duration

	db      *sql.DB
	cron    *cron.Cron
	gate    gate.Gate
	mu      sync.Mutex
	entries map[string]cron.EntryID
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds configuration for the Cron plugin.
type Config struct {
	DBPath       string        `koanf:"db_path" json:"db_path" yaml:"db_path"`
	SyncInterval time.Duration `koanf:"sync_interval" json:"sync_interval" yaml:"sync_interval"`
}

// DefaultConfig returns the default Cron plugin configuration.
func DefaultConfig() Config {
	return Config{
		DBPath:       "./data/cron.db",
		SyncInterval: 5 * time.Second,
	}
}

// Validate checks Cron plugin configuration invariants.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.SyncInterval <= 0 {
		return fmt.Errorf("sync_interval must be > 0, got %s", c.SyncInterval)
	}
	return nil
}

// New creates a self-contained Cron Binding storing schedules in dbPath (e.g. ./data/cron.db).
func New(dbPath string, syncInterval time.Duration) *Binding {
	return NewWithConfig(Config{DBPath: dbPath, SyncInterval: syncInterval})
}

// NewWithConfig creates a self-contained Cron Binding from Config.
func NewWithConfig(cfg Config) *Binding {
	if cfg.DBPath == "" {
		cfg.DBPath = "./data/cron.db"
	}
	if cfg.SyncInterval <= 0 {
		cfg.SyncInterval = 5 * time.Second
	}
	return &Binding{
		dbPath:       cfg.DBPath,
		syncInterval: cfg.SyncInterval,
		cron:         cron.New(),
		entries:      make(map[string]cron.EntryID),
	}
}

func (b *Binding) Name() string { return "cron" }

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.openDB(); err != nil {
		return err
	}

	// Register step executors so Starlark pipelines can call `env.cron.create|list|delete`.
	r.RegisterStep(&stepExec{binding: b, stepType: "cron.create"})
	r.RegisterStep(&stepExec{binding: b, stepType: "cron.list"})
	r.RegisterStep(&stepExec{binding: b, stepType: "cron.delete"})

	r.AddBackground("cron", b.runLoop)
	return nil
}

func (b *Binding) openDB() error {
	if b.dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(b.dbPath), 0o755); err != nil {
			return fmt.Errorf("create cron db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", b.dbPath)
	if err != nil {
		return fmt.Errorf("open cron sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return err
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS schedules (
	id            TEXT PRIMARY KEY,
	owner         TEXT NOT NULL DEFAULT '',
	pipeline_name TEXT NOT NULL,
	cron_expr     TEXT NOT NULL,
	inputs        TEXT NOT NULL DEFAULT '{}',
	secrets       TEXT NOT NULL DEFAULT '{}',
	enabled       INTEGER NOT NULL DEFAULT 1,
	created_at    TEXT NOT NULL
);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return err
	}
	_, _ = db.Exec(`ALTER TABLE schedules ADD COLUMN owner TEXT NOT NULL DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE schedules ADD COLUMN secrets TEXT NOT NULL DEFAULT '{}'`)
	b.db = db
	return nil
}

func (b *Binding) runLoop(ctx context.Context, host plugin.Host) error {
	defer func() {
		stopCtx := b.cron.Stop()
		<-stopCtx.Done()
		if b.db != nil {
			_ = b.db.Close()
		}
	}()

	b.mu.Lock()
	b.gate = host.Gate()
	b.mu.Unlock()

	if err := b.syncAll(ctx); err != nil {
		log.Printf("[cron] initial sync warning: %v", err)
	}
	b.cron.Start()

	ticker := time.NewTicker(b.syncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := b.syncAll(ctx); err != nil {
				log.Printf("[cron] sync error: %v", err)
			}
		}
	}
}

func (b *Binding) syncAll(ctx context.Context) error {
	desired := make(map[string]*Schedule)

	// Dynamic schedules owned exclusively by cron.db (Core has zero trigger concept).
	scheds, err := b.listSchedules(ctx)
	if err != nil {
		return err
	}
	for _, sc := range scheds {
		if sc.Enabled {
			desired["db:"+sc.ID] = sc
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	for key, entryID := range b.entries {
		if _, ok := desired[key]; !ok {
			b.cron.Remove(entryID)
			delete(b.entries, key)
			log.Printf("[cron] removed schedule %s", key)
		}
	}

	for key, sc := range desired {
		if _, exists := b.entries[key]; exists {
			continue
		}
		sched := sc
		entryID, err := b.cron.AddFunc(sched.CronExpr, func() {
			b.fire(sched)
		})
		if err != nil {
			log.Printf("[cron] invalid schedule %s (%q): %v", key, sched.CronExpr, err)
			continue
		}
		b.entries[key] = entryID
		log.Printf("[cron] registered schedule %s -> pipeline=%s expr=%q", key, sched.PipelineName, sched.CronExpr)
	}
	return nil
}

func (b *Binding) fire(sc *Schedule) {
	b.mu.Lock()
	g := b.gate
	b.mu.Unlock()
	if g == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := g.Command(ctx, gate.ExecuteRequest{
		PipelineName: sc.PipelineName,
		Inputs:       sc.Inputs,
		Secrets:      sc.Secrets,
	})
	if err != nil {
		log.Printf("[cron] pipeline=%s schedule=%s failed: %v", sc.PipelineName, sc.ID, err)
		return
	}
	log.Printf("[cron] fired pipeline=%s schedule=%s run_id=%s status=%s", sc.PipelineName, sc.ID, res.RunID, res.Status)
}

func (b *Binding) createSchedule(ctx context.Context, sc *Schedule) error {
	inputs := sc.Inputs
	if inputs == nil {
		inputs = map[string]any{}
	}
	inputsJSON, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	secrets := sc.Secrets
	if secrets == nil {
		secrets = map[string]string{}
	}
	secretsJSON, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	enabled := 0
	if sc.Enabled {
		enabled = 1
	}
	_, err = b.db.ExecContext(ctx, `
		INSERT INTO schedules (id, owner, pipeline_name, cron_expr, inputs, secrets, enabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, sc.ID, sc.Owner, sc.PipelineName, sc.CronExpr, string(inputsJSON), string(secretsJSON), enabled, sc.CreatedAt.Format(time.RFC3339Nano))
	return err
}

func (b *Binding) getSchedule(ctx context.Context, id string) (*Schedule, error) {
	row := b.db.QueryRowContext(ctx, `
		SELECT id, owner, pipeline_name, cron_expr, inputs, secrets, enabled, created_at
		FROM schedules WHERE id = ?`, id)
	var (
		sc          Schedule
		inputsJSON  string
		secretsJSON string
		enabled     int
		createdStr  string
	)
	if err := row.Scan(&sc.ID, &sc.Owner, &sc.PipelineName, &sc.CronExpr, &inputsJSON, &secretsJSON, &enabled, &createdStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: schedule %q", gate.ErrNotFound, id)
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(inputsJSON), &sc.Inputs)
	_ = json.Unmarshal([]byte(secretsJSON), &sc.Secrets)
	sc.Enabled = enabled != 0
	sc.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	return &sc, nil
}

func (b *Binding) listSchedules(ctx context.Context) ([]*Schedule, error) {
	rows, err := b.db.QueryContext(ctx, `
		SELECT id, owner, pipeline_name, cron_expr, inputs, secrets, enabled, created_at
		FROM schedules ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*Schedule
	for rows.Next() {
		var (
			sc          Schedule
			inputsJSON  string
			secretsJSON string
			enabled     int
			createdStr  string
		)
		if err := rows.Scan(&sc.ID, &sc.Owner, &sc.PipelineName, &sc.CronExpr, &inputsJSON, &secretsJSON, &enabled, &createdStr); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(inputsJSON), &sc.Inputs)
		_ = json.Unmarshal([]byte(secretsJSON), &sc.Secrets)
		sc.Enabled = enabled != 0
		sc.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, &sc)
	}
	return out, rows.Err()
}

func (b *Binding) deleteSchedule(ctx context.Context, id string) error {
	_, err := b.db.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, id)
	return err
}

// --- StepExecutor for cron.create / cron.list / cron.delete ---

type stepExec struct {
	binding  *Binding
	stepType string
}

func (s *stepExec) Type() string { return s.stepType }

func (s *stepExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{
		ReadOnly: s.stepType == "cron.list",
		Modes:    plugin.StepBoth,
	}
}

func (s *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	switch s.stepType {
	case "cron.create":
		pipelineName, _ := step.Config["pipeline"].(string)
		if pipelineName == "" {
			pipelineName, _ = state.Inputs["pipeline"].(string)
		}
		cronExpr, _ := step.Config["cron"].(string)
		if cronExpr == "" {
			cronExpr, _ = state.Inputs["cron"].(string)
		}
		if pipelineName == "" || cronExpr == "" {
			return nil, fmt.Errorf("cron.create requires 'pipeline' and 'cron' inputs")
		}
		schedInputs, _ := step.Config["inputs"].(map[string]any)
		if schedInputs == nil {
			schedInputs, _ = state.Inputs["inputs"].(map[string]any)
		}
		if schedInputs == nil {
			schedInputs = make(map[string]any)
			for k, v := range state.Inputs {
				if k != "pipeline" && k != "cron" && k != "owner" {
					schedInputs[k] = v
				}
			}
		}
		schedSecrets := map[string]string{}
		if state.Secrets != nil {
			if tok, err := state.Secrets.Get(ctx, "runner", "token"); err == nil && tok != "" {
				schedSecrets["token"] = tok
			}
		}
		sc := &Schedule{
			ID:           fmt.Sprintf("sch_%d", time.Now().UnixNano()),
			Owner:        resolveOwner(ctx, step, state),
			PipelineName: pipelineName,
			CronExpr:     cronExpr,
			Inputs:       schedInputs,
			Secrets:      schedSecrets,
			Enabled:      true,
			CreatedAt:    time.Now().UTC(),
		}
		if err := s.binding.createSchedule(ctx, sc); err != nil {
			return nil, err
		}
		_ = s.binding.syncAll(ctx)
		return map[string]any{
			"schedule_id": sc.ID,
			"owner":       sc.Owner,
			"pipeline":    sc.PipelineName,
			"cron":        sc.CronExpr,
			"inputs":      sc.Inputs,
		}, nil

	case "cron.list":
		scheds, err := s.binding.listSchedules(ctx)
		if err != nil {
			return nil, err
		}
		if scheds == nil {
			scheds = []*Schedule{}
		}
		return map[string]any{"schedules": scheds}, nil

	case "cron.delete":
		schedID, _ := step.Config["schedule_id"].(string)
		if schedID == "" {
			schedID, _ = state.Inputs["schedule_id"].(string)
		}
		if schedID == "" {
			return nil, fmt.Errorf("cron.delete requires 'schedule_id' input")
		}
		sc, err := s.binding.getSchedule(ctx, schedID)
		if err != nil {
			return nil, err
		}
		force, _ := step.Config["force"].(bool)
		if !force && sc.Owner != "" {
			actorID := resolveOwner(ctx, step, state)
			if actorID == "" {
				return nil, gate.ErrUnauthorized
			}
			if sc.Owner != actorID {
				return nil, fmt.Errorf("%w: schedule %q is owned by %q", gate.ErrForbidden, sc.ID, sc.Owner)
			}
		}
		if err := s.binding.deleteSchedule(ctx, schedID); err != nil {
			return nil, err
		}
		_ = s.binding.syncAll(ctx)
		return map[string]any{"deleted": schedID}, nil

	default:
		return nil, fmt.Errorf("unknown cron step %q", s.stepType)
	}
}

func resolveOwner(ctx context.Context, step gate.StepSpec, state *plugin.StepState) string {
	if owner, ok := step.Config["owner"].(string); ok && owner != "" {
		return owner
	}
	if state != nil && state.Vars != nil {
		if actorID, err := state.Vars.Get(ctx, "runner", "actor_id"); err == nil && actorID != "" {
			return actorID
		}
	}
	return ""
}
