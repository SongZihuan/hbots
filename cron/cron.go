// Package cron is the in-process scheduled polling subsystem.
//
// Callers populate Config in process. This package does not read configuration
// files or environment variables, and it does not import botgate, hbots, or
// sibling subsystems. After ctx is cancelled, Run stops timers, waits for
// in-flight jobs, and returns nil.
package cron

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const storeFileMode, maxErrorLen = 0o600, 256

// JobSpec describes one polling job.
type JobSpec struct {
	Name      string
	Interval  time.Duration
	Immediate bool
	Payload   map[string]any
}

// Runner executes one job trigger. EventSink is the same callback shape.
type Runner func(ctx context.Context, job JobSpec) error

// EventSink adapts an event publisher to the scheduler callback.
type EventSink = Runner

// Config is the pure Go configuration for the cron subsystem.
type Config struct {
	DBPath       string
	SyncInterval time.Duration
	Jobs         []JobSpec
	Runner       Runner
	OnError      func(JobSpec, error)
}

// JobStatus is the observable state of one job.
type JobStatus struct {
	Name        string    `json:"name"`
	LastTrigger time.Time `json:"last_trigger,omitempty"`
	LastFinish  time.Time `json:"last_finish,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	SkipCount   int64     `json:"skip_count"`
	Running     bool      `json:"-"`
}

type diskState struct {
	Jobs map[string]JobStatus `json:"jobs"`
}

type jobRuntime struct {
	spec    JobSpec
	status  JobStatus
	running bool
	done    chan struct{}
}

// Scheduler owns job timers, overlap guards, and persisted status.
type Scheduler struct {
	path      string
	syncEvery time.Duration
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
		if job.Interval <= 0 {
			return fmt.Errorf("job %q interval must be > 0, got %s", name, job.Interval)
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
	state, err := loadState(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	s := &Scheduler{path: cfg.DBPath, syncEvery: cfg.SyncInterval, run: cfg.Runner, onError: cfg.OnError}
	for _, job := range cfg.Jobs {
		spec := cloneJob(job)
		st := state.Jobs[spec.Name]
		st.Name, st.Running = spec.Name, false
		s.jobs = append(s.jobs, &jobRuntime{spec: spec, status: st})
	}
	return s, nil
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

// Run starts job timers until ctx is cancelled, then waits for in-flight jobs and returns nil.
func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("cron scheduler already running")
	}
	s.started = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.started = false; s.mu.Unlock() }()

	var wg sync.WaitGroup
	for _, job := range s.jobs {
		wg.Add(1)
		go func(j *jobRuntime) { defer wg.Done(); s.loop(ctx, j) }(job)
	}
	if s.syncEvery > 0 {
		wg.Add(1)
		go func() { defer wg.Done(); s.syncLoop(ctx) }()
	}
	wg.Wait()
	_ = s.persist()
	return nil
}

func (s *Scheduler) loop(ctx context.Context, job *jobRuntime) {
	if ctx.Err() != nil {
		return
	}
	if job.spec.Immediate {
		s.tryStart(ctx, job)
	}
	ticker := time.NewTicker(job.spec.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.waitIdle(job)
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				s.waitIdle(job)
				return
			}
			s.tryStart(ctx, job)
		}
	}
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
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	if job.running {
		job.status.SkipCount++
		s.mu.Unlock()
		_ = s.persist()
		return
	}
	job.running, job.status.Running, job.status.LastTrigger = true, true, time.Now().UTC()
	job.done = make(chan struct{})
	done, spec := job.done, job.spec
	s.mu.Unlock()
	_ = s.persist()
	go s.invoke(ctx, job, spec, done)
}

func (s *Scheduler) invoke(ctx context.Context, job *jobRuntime, spec JobSpec, done chan struct{}) {
	defer close(done)
	err := s.call(ctx, spec)
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		err = nil
	}
	s.mu.Lock()
	job.status.LastFinish = time.Now().UTC()
	job.status.LastError = ""
	if err != nil {
		job.status.LastError = summarize(err)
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
	state := diskState{Jobs: make(map[string]JobStatus, len(s.jobs))}
	for _, job := range s.jobs {
		st := job.status
		st.Running = false
		state.Jobs[job.spec.Name] = st
	}
	return saveState(s.path, state)
}

func cloneJob(job JobSpec) JobSpec {
	job.Name = strings.TrimSpace(job.Name)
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

func summarize(err error) string {
	if msg := err.Error(); len(msg) > maxErrorLen {
		return msg[:maxErrorLen]
	} else {
		return msg
	}
}

func loadState(path string) (diskState, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return diskState{Jobs: map[string]JobStatus{}}, nil
	}
	var state diskState
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	if state.Jobs == nil {
		state.Jobs = map[string]JobStatus{}
	}
	return state, err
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
