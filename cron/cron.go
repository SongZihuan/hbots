// Package cron is the in-process scheduled polling subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems. After ctx is cancelled, Run waits for in-flight jobs and returns nil.
package cron

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cronv3 "github.com/robfig/cron/v3"
	_ "modernc.org/sqlite"
)

const storeFileMode, maxErrorLen = 0o600, 256

type JobSpec struct {
	Name      string
	Schedule  string
	Interval  time.Duration
	Immediate bool
	Payload   map[string]any
}

// Runner executes one job trigger. EventSink is the same callback shape.
type Runner func(ctx context.Context, job JobSpec) error

type EventSink = Runner

type Config struct {
	DBPath       string
	SyncInterval time.Duration
	Location     *time.Location
	Jobs         []JobSpec
	Runner       Runner
	OnError      func(JobSpec, error)
}

type JobStatus struct {
	Name        string    `json:"name"`
	LastTrigger time.Time `json:"last_trigger,omitempty"`
	LastFinish  time.Time `json:"last_finish,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	SkipCount   int64     `json:"skip_count"`
	Running     bool      `json:"-"`
}

type intervalSchedule time.Duration

func (d intervalSchedule) Next(t time.Time) time.Time { return t.Add(time.Duration(d)) }

type jobRuntime struct {
	spec     JobSpec
	schedule cronv3.Schedule
	status   JobStatus
	running  bool
	done     chan struct{}
}

type Scheduler struct {
	db        *sql.DB
	syncEvery time.Duration
	loc       *time.Location
	run       Runner
	onError   func(JobSpec, error)
	mu        sync.Mutex
	jobs      []*jobRuntime
	started   bool
}

// Validate checks cron configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.SyncInterval < 0 {
		return fmt.Errorf("sync_interval must be >= 0, got %s", c.SyncInterval)
	}
	seen := map[string]struct{}{}
	for _, job := range c.Jobs {
		name := strings.TrimSpace(job.Name)
		if name == "" {
			return fmt.Errorf("job name is required")
		}
		if _, err := parseJobSchedule(job, time.Local); err != nil {
			return err
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("duplicate job name %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// New constructs a scheduler and reloads persisted job status when present.
func New(cfg Config) (*Scheduler, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if len(cfg.Jobs) > 0 && cfg.Runner == nil {
		return nil, fmt.Errorf("runner is required")
	}
	db, err := openDB(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}
	s := &Scheduler{db: db, syncEvery: cfg.SyncInterval, loc: loc, run: cfg.Runner, onError: cfg.OnError}
	if err := s.syncJobs(cfg.Jobs); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the SQLite handle.
func (s *Scheduler) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// Status returns a snapshot of every configured job.
func (s *Scheduler) Status() []JobStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]JobStatus, 0, len(s.jobs))
	for _, job := range s.jobs {
		st := job.status
		st.Running = job.running
		out = append(out, st)
	}
	return out
}

// Run starts the cron engine until ctx is cancelled, then waits for in-flight jobs and returns nil.
func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("cron scheduler already running")
	}
	s.started = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.started = false; s.mu.Unlock() }()

	if ctx.Err() != nil {
		return nil
	}
	// Evaluate unspecified and CRON_TZ=Local schedules in the process local zone.
	// Config.Location is applied only to schedules that do not name a timezone.
	engine := cronv3.New(cronv3.WithLocation(time.Local), cronv3.WithLogger(cronv3.DiscardLogger))
	for _, job := range s.jobs {
		j := job
		engine.Schedule(j.schedule, cronv3.FuncJob(func() { s.tryStart(ctx, j) }))
	}
	for _, job := range s.jobs {
		if job.spec.Immediate {
			s.tryStart(ctx, job)
		}
	}
	if ctx.Err() != nil {
		for _, job := range s.jobs {
			s.waitIdle(job)
		}
		_ = s.persist()
		return nil
	}
	engine.Start()

	var wg sync.WaitGroup
	if s.syncEvery > 0 {
		wg.Add(1)
		go func() { defer wg.Done(); s.syncLoop(ctx) }()
	}
	<-ctx.Done()
	stopped := engine.Stop()
	for _, job := range s.jobs {
		s.waitIdle(job)
	}
	<-stopped.Done()
	wg.Wait()
	_ = s.persist()
	return nil
}

func (s *Scheduler) syncLoop(ctx context.Context) {
	ticker := time.NewTicker(s.syncEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.persist()
		}
	}
}

func (s *Scheduler) tryStart(ctx context.Context, job *jobRuntime) {
	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	if job.running {
		job.status.SkipCount++
		s.mu.Unlock()
		_ = s.persist()
		return
	}
	prevTrigger := job.status.LastTrigger
	job.running, job.status.Running, job.status.LastTrigger = true, true, time.Now().UTC()
	job.done = make(chan struct{})
	done, spec := job.done, job.spec
	s.mu.Unlock()
	_ = s.persist()
	if ctx.Err() != nil {
		s.mu.Lock()
		job.running, job.status.Running, job.status.LastTrigger = false, false, prevTrigger
		s.mu.Unlock()
		close(done)
		_ = s.persist()
		return
	}
	go s.invoke(ctx, job, spec, done)
}

func (s *Scheduler) invoke(ctx context.Context, job *jobRuntime, spec JobSpec, done chan struct{}) {
	defer close(done)
	err := s.call(ctx, spec)
	interrupted := err != nil && ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
	if interrupted {
		err = nil
	}
	s.mu.Lock()
	job.status.LastFinish = time.Now().UTC()
	if !interrupted {
		job.status.LastError = ""
		if err != nil {
			job.status.LastError = summarize(err)
		}
	}
	s.mu.Unlock()
	if err != nil && s.onError != nil {
		func() { defer func() { _ = recover() }(); s.onError(spec, err) }()
	}
	_ = s.persist()
	s.mu.Lock()
	job.running, job.status.Running = false, false
	s.mu.Unlock()
}

func (s *Scheduler) call(ctx context.Context, spec JobSpec) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("job panic: %v", rec)
		}
	}()
	return s.run(ctx, cloneJob(spec))
}

func cloneJob(job JobSpec) JobSpec {
	job.Name = strings.TrimSpace(job.Name)
	job.Schedule = strings.TrimSpace(job.Schedule)
	if job.Payload == nil {
		return job
	}
	payload := make(map[string]any, len(job.Payload))
	for k, v := range job.Payload {
		payload[k] = v
	}
	job.Payload = payload
	return job
}

func (s *Scheduler) waitIdle(job *jobRuntime) {
	s.mu.Lock()
	done := job.done
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *Scheduler) persist() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("cron store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, job := range s.jobs {
		if _, err := tx.Exec(`UPDATE jobs SET last_run=?, last_finish=?, next_run=?, last_error=?, skip_count=? WHERE name=?`,
			fmtTime(job.status.LastTrigger), fmtTime(job.status.LastFinish), nextRun(job), job.status.LastError, job.status.SkipCount, job.spec.Name); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func summarize(err error) string {
	if msg := err.Error(); len(msg) > maxErrorLen {
		return msg[:maxErrorLen]
	} else {
		return msg
	}
}

func openDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE, storeFileMode)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	if err := chmodStore(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		`CREATE TABLE IF NOT EXISTS jobs (name TEXT PRIMARY KEY, interval_ns INTEGER NOT NULL, schedule TEXT NOT NULL DEFAULT '', immediate INTEGER NOT NULL, payload TEXT NOT NULL DEFAULT '{}', last_run TEXT NOT NULL DEFAULT '', last_finish TEXT NOT NULL DEFAULT '', next_run TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '', skip_count INTEGER NOT NULL DEFAULT 0)`,
	} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(`ALTER TABLE jobs ADD COLUMN schedule TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		_ = db.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func chmodStore(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, storeFileMode); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *Scheduler) syncJobs(jobs []JobSpec) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		spec := cloneJob(job)
		sched, err := parseJobSchedule(spec, s.loc)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		st := JobStatus{Name: spec.Name}
		var lastRun, lastFinish string
		err = tx.QueryRow(`SELECT last_run, last_finish, last_error, skip_count FROM jobs WHERE name=?`, spec.Name).
			Scan(&lastRun, &lastFinish, &st.LastError, &st.SkipCount)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			_ = tx.Rollback()
			return err
		}
		st.LastTrigger, st.LastFinish = parseTime(lastRun), parseTime(lastFinish)
		rt := &jobRuntime{spec: spec, schedule: sched, status: st}
		payload, err := json.Marshal(spec.Payload)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		imm := 0
		if spec.Immediate {
			imm = 1
		}
		if _, err := tx.Exec(`INSERT INTO jobs (name, interval_ns, schedule, immediate, payload, last_run, last_finish, next_run, last_error, skip_count) VALUES (?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(name) DO UPDATE SET interval_ns=excluded.interval_ns, schedule=excluded.schedule, immediate=excluded.immediate, payload=excluded.payload`,
			spec.Name, int64(spec.Interval), spec.Schedule, imm, string(payload), fmtTime(st.LastTrigger), fmtTime(st.LastFinish), nextRun(rt), st.LastError, st.SkipCount); err != nil {
			_ = tx.Rollback()
			return err
		}
		s.jobs = append(s.jobs, rt)
	}
	return tx.Commit()
}

func parseJobSchedule(job JobSpec, loc *time.Location) (cronv3.Schedule, error) {
	name := strings.TrimSpace(job.Name)
	spec := strings.TrimSpace(job.Schedule)
	if spec == "" {
		if job.Interval <= 0 {
			return nil, fmt.Errorf("job %q needs schedule or interval > 0, got %s", name, job.Interval)
		}
		return intervalSchedule(job.Interval), nil
	}
	if hasExplicitTZ(spec) && !strings.Contains(spec, " ") {
		return nil, fmt.Errorf("job %q schedule: timezone prefix requires a schedule", name)
	}
	if err := checkEvery(spec); err != nil {
		return nil, fmt.Errorf("job %q schedule: %w", name, err)
	}
	sched, err := cronv3.ParseStandard(spec)
	if err != nil {
		return nil, fmt.Errorf("job %q schedule: %w", name, err)
	}
	if ss, ok := sched.(*cronv3.SpecSchedule); ok && !hasExplicitTZ(spec) {
		ss.Location = loc
	}
	return sched, nil
}

func hasExplicitTZ(spec string) bool {
	return strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=")
}

func checkEvery(spec string) error {
	body := spec
	if hasExplicitTZ(spec) {
		i := strings.IndexByte(spec, ' ')
		if i < 0 {
			return nil
		}
		body = strings.TrimSpace(spec[i:])
	}
	const prefix = "@every "
	if !strings.HasPrefix(body, prefix) {
		return nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(body[len(prefix):]))
	if err != nil {
		return err
	}
	if d <= 0 {
		return fmt.Errorf("@every duration must be > 0")
	}
	return nil
}

func nextRun(job *jobRuntime) string {
	if job.schedule == nil {
		return ""
	}
	return fmtTime(job.schedule.Next(time.Now()))
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}
