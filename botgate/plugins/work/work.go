package workbinding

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

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// WorkStatus represents the lifecycle state of an assigned Work item.
type WorkStatus string

const (
	WorkPending  WorkStatus = "pending"
	WorkReplied  WorkStatus = "replied"
	WorkTimedOut WorkStatus = "timed_out"
	WorkCanceled WorkStatus = "canceled"
)

// Work is a durable ticket dispatched by plugins/work to an assignee.
type Work struct {
	ID        string            `json:"id"`
	RunID     string            `json:"run_id"`
	StepID    string            `json:"step_id"`
	Assignee  string            `json:"assignee"`
	Prompt    string            `json:"prompt"`
	Fields    map[string]string `json:"fields,omitempty"`
	Reply     map[string]any    `json:"reply,omitempty"`
	Status    WorkStatus        `json:"status"`
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// Binding is a self-contained Human/Agent Work & Approval plugin.
// It owns its own SQLite database (works.db) and registers `work.create`, `work.list`,
// and `work.reply`. Workflow wakeups are orchestrated in Starlark (e.g. via `env.sys.emit_event`).
// It imports ONLY pkg/gate and pkg/plugin and never touches Core's database.
type Binding struct {
	dbPath string
	db     *sql.DB
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds configuration for the Work/Approval plugin.
type Config struct {
	DBPath string `koanf:"db_path" json:"db_path" yaml:"db_path"`
}

// DefaultConfig returns the default Work plugin configuration.
func DefaultConfig() Config {
	return Config{
		DBPath: "./data/works.db",
	}
}

// Validate checks Work plugin configuration invariants.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}

// New creates a Work Binding storing tickets in dbPath (e.g. ./data/works.db).
func New(dbPath string) *Binding {
	return NewWithConfig(Config{DBPath: dbPath})
}

// NewWithConfig creates a Work Binding from Config.
func NewWithConfig(cfg Config) *Binding {
	if cfg.DBPath == "" {
		cfg.DBPath = "./data/works.db"
	}
	return &Binding{dbPath: cfg.DBPath}
}

func (b *Binding) Name() string { return "work" }

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.openDB(); err != nil {
		return err
	}

	r.RegisterStep(&stepExec{binding: b, stepType: "work.create"})
	r.RegisterStep(&stepExec{binding: b, stepType: "work.list"})
	r.RegisterStep(&stepExec{binding: b, stepType: "work.reply"})

	r.AddBackground("work-db-lifecycle", func(ctx context.Context, _ plugin.Host) error {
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
			return fmt.Errorf("create works db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", b.dbPath)
	if err != nil {
		return fmt.Errorf("open works sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return err
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS works (
	id         TEXT PRIMARY KEY,
	run_id     TEXT NOT NULL,
	step_id    TEXT NOT NULL,
	assignee   TEXT NOT NULL,
	prompt     TEXT NOT NULL,
	fields     TEXT NOT NULL DEFAULT '{}',
	reply      TEXT NOT NULL DEFAULT '{}',
	status     TEXT NOT NULL,
	expires_at TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_works_assignee_status ON works(assignee, status);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return err
	}
	b.db = db
	return nil
}

type stepExec struct {
	binding  *Binding
	stepType string
}

func (e *stepExec) Type() string { return e.stepType }

func (e *stepExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{
		ReadOnly: e.stepType == "work.list",
		Modes:    plugin.StepBoth,
	}
}

func (e *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	switch e.stepType {
	case "work.create":
		assignee, _ := step.Config["assignee"].(string)
		prompt, _ := step.Config["prompt"].(string)
		if assignee == "" {
			return nil, fmt.Errorf("work.create requires 'assignee'")
		}
		fields := map[string]string{}
		if rawFields, ok := step.Config["fields"].(map[string]any); ok {
			for k, v := range rawFields {
				fields[k] = fmt.Sprint(v)
			}
		}

		now := time.Now().UTC()
		var expiresAt *time.Time
		if timeoutStr, ok := step.Config["timeout"].(string); ok && timeoutStr != "" {
			if d, err := time.ParseDuration(timeoutStr); err == nil && d > 0 {
				t := now.Add(d)
				expiresAt = &t
			}
		}

		runID := ""
		if state.Run != nil {
			runID = state.Run.ID
		}
		work := &Work{
			ID:        fmt.Sprintf("wrk_%d", now.UnixNano()),
			RunID:     runID,
			StepID:    step.ID,
			Assignee:  assignee,
			Prompt:    prompt,
			Fields:    fields,
			Status:    WorkPending,
			ExpiresAt: expiresAt,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := e.binding.createWork(ctx, work); err != nil {
			return nil, err
		}
		return map[string]any{
			"work_id":  work.ID,
			"run_id":   work.RunID,
			"assignee": work.Assignee,
			"status":   string(work.Status),
		}, nil

	case "work.list":
		actorID, err := e.resolveActorID(ctx, step, state)
		if err != nil {
			return nil, err
		}
		onlyPending := true
		allVal := step.Config["all"]
		if allVal == nil {
			allVal = state.Inputs["all"]
		}
		if all, ok := allVal.(bool); ok && all {
			onlyPending = false
		} else if allStr, ok := allVal.(string); ok && allStr == "true" {
			onlyPending = false
		}
		works, err := e.binding.listWorksByAssignee(ctx, actorID, onlyPending)
		if err != nil {
			return nil, err
		}
		if works == nil {
			works = []*Work{}
		}
		return map[string]any{"works": works}, nil

	case "work.reply":
		actorID, err := e.resolveActorID(ctx, step, state)
		if err != nil {
			return nil, err
		}
		workID, _ := step.Config["work_id"].(string)
		if workID == "" {
			workID, _ = state.Inputs["work_id"].(string)
		}
		if workID == "" {
			return nil, fmt.Errorf("work.reply requires 'work_id' input")
		}
		reply, _ := step.Config["reply"].(map[string]any)
		if reply == nil {
			reply, _ = state.Inputs["reply"].(map[string]any)
		}
		if reply == nil {
			reply = make(map[string]any)
			for k, v := range state.Inputs {
				if k != "work_id" && k != "assignee" {
					reply[k] = v
				}
			}
		}

		work, err := e.binding.getWork(ctx, workID)
		if err != nil {
			return nil, err
		}
		if work.Assignee != actorID {
			return nil, fmt.Errorf("%w: work %q is not assigned to %q", gate.ErrForbidden, work.ID, actorID)
		}
		if work.Status != WorkPending {
			return nil, fmt.Errorf("%w: work %q is already %s", gate.ErrInvalidState, work.ID, work.Status)
		}
		if err := e.binding.completeWork(ctx, work.ID, reply); err != nil {
			return nil, err
		}
		return map[string]any{
			"work_id": work.ID,
			"run_id":  work.RunID,
			"status":  string(WorkReplied),
			"reply":   reply,
		}, nil

	default:
		return nil, fmt.Errorf("unknown work step %q", e.stepType)
	}
}

func (e *stepExec) resolveActorID(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (string, error) {
	if id, ok := step.Config["assignee"].(string); ok && id != "" {
		return id, nil
	}
	if state.Vars != nil {
		if id, err := state.Vars.Get(ctx, "runner", "actor_id"); err == nil && id != "" {
			return id, nil
		}
	}
	if id, ok := state.Inputs["assignee"].(string); ok && id != "" {
		return id, nil
	}
	return "", gate.ErrUnauthorized
}

func (b *Binding) createWork(ctx context.Context, work *Work) error {
	fields := work.Fields
	if fields == nil {
		fields = map[string]string{}
	}
	fieldsJSON, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	reply := work.Reply
	if reply == nil {
		reply = map[string]any{}
	}
	replyJSON, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	var expires sql.NullString
	if work.ExpiresAt != nil {
		expires = sql.NullString{String: work.ExpiresAt.Format(time.RFC3339Nano), Valid: true}
	}
	_, err = b.db.ExecContext(ctx, `
		INSERT INTO works (id, run_id, step_id, assignee, prompt, fields, reply, status, expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, work.ID, work.RunID, work.StepID, work.Assignee, work.Prompt, string(fieldsJSON), string(replyJSON),
		string(work.Status), expires, work.CreatedAt.Format(time.RFC3339Nano), work.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (b *Binding) getWork(ctx context.Context, id string) (*Work, error) {
	row := b.db.QueryRowContext(ctx, `
		SELECT id, run_id, step_id, assignee, prompt, fields, reply, status, expires_at, created_at, updated_at
		FROM works WHERE id = ?`, id)
	return scanWork(row)
}

func (b *Binding) listWorksByAssignee(ctx context.Context, agentID string, onlyPending bool) ([]*Work, error) {
	query := `SELECT id, run_id, step_id, assignee, prompt, fields, reply, status, expires_at, created_at, updated_at
		FROM works WHERE assignee = ?`
	args := []any{agentID}
	if onlyPending {
		query += ` AND status = ?`
		args = append(args, string(WorkPending))
	}
	query += ` ORDER BY created_at DESC`

	rows, err := b.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var works []*Work
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		works = append(works, w)
	}
	return works, rows.Err()
}

func (b *Binding) completeWork(ctx context.Context, id string, reply map[string]any) error {
	if reply == nil {
		reply = map[string]any{}
	}
	replyJSON, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	_, err = b.db.ExecContext(ctx, `
		UPDATE works SET reply = ?, status = ?, updated_at = ? WHERE id = ?
	`, string(replyJSON), string(WorkReplied), time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWork(row rowScanner) (*Work, error) {
	var (
		w          Work
		fieldsJSON string
		replyJSON  string
		statusStr  string
		expires    sql.NullString
		createdStr string
		updatedStr string
	)
	if err := row.Scan(&w.ID, &w.RunID, &w.StepID, &w.Assignee, &w.Prompt, &fieldsJSON, &replyJSON, &statusStr, &expires, &createdStr, &updatedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, gate.ErrNotFound
		}
		return nil, err
	}
	w.Status = WorkStatus(statusStr)
	_ = json.Unmarshal([]byte(fieldsJSON), &w.Fields)
	_ = json.Unmarshal([]byte(replyJSON), &w.Reply)
	if expires.Valid {
		t, _ := time.Parse(time.RFC3339Nano, expires.String)
		w.ExpiresAt = &t
	}
	w.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	w.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return &w, nil
}
