package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	cronv3 "github.com/robfig/cron/v3"
)

type jobRuntime struct {
	spec     JobSpec
	schedule cronv3.Schedule
	status   JobStatus
	entryID  cronv3.EntryID
	running  bool
	removed  bool
}

type Service struct {
	db           *sql.DB
	syncEvery    time.Duration
	loc          *time.Location
	run          Runner
	onError      func(JobSpec, error)
	triggerToken string
	mu           sync.Mutex
	jobs         []*jobRuntime
	engine       *cronv3.Cron
	runCtx       context.Context
	wg           sync.WaitGroup
	started      bool
}

// New constructs a Service and reloads persisted job status when present.
func New(cfg Config) (*Service, error) {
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
	tokBuf := make([]byte, 16)
	if _, err := rand.Read(tokBuf); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Service{db: db, syncEvery: cfg.SyncInterval, loc: loc, run: cfg.Runner, onError: cfg.OnError, triggerToken: hex.EncodeToString(tokBuf)}
	if err := s.syncJobs(cfg.Jobs); err != nil {
		_ = db.Close()
		return nil, err
	}
	if len(s.jobs) > 0 && s.run == nil {
		_ = db.Close()
		return nil, fmt.Errorf("runner is required")
	}
	return s, nil
}

// Close releases the SQLite handle.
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

// Status returns a snapshot of every configured job.
func (s *Service) Status() []JobStatus {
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

// TriggerToken returns the process-local token attached to cron-initiated executions.
func (s *Service) TriggerToken() string {
	if s == nil {
		return ""
	}
	return s.triggerToken
}

// VerifyTriggerToken verifies a token against this service's process-local trigger token.
func (s *Service) VerifyTriggerToken(token string) bool {
	if s == nil || s.triggerToken == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.triggerToken)) == 1
}

// Invoke runs one pipeline through the cron runner and waits until that trigger returns.
// The runner injects the process-local cron_token; this does not persist a job.
func (s *Service) Invoke(ctx context.Context, pipeline string, inputs map[string]any) error {
	if s == nil || s.run == nil {
		return fmt.Errorf("runner is required")
	}
	pipeline = strings.TrimSpace(pipeline)
	if pipeline == "" {
		return fmt.Errorf("pipeline is required")
	}
	payload := make(map[string]any, len(inputs)+1)
	for key, value := range inputs {
		if key != "pipeline" {
			payload[key] = value
		}
	}
	payload["pipeline"] = pipeline
	return s.run(ctx, JobSpec{Name: pipeline, Payload: payload})
}

// Register adds or updates a cron job at runtime and persists it in SQLite.
func (s *Service) Register(spec JobSpec) error {
	spec = cloneJob(spec)
	if spec.Name == "" {
		return fmt.Errorf("job name is required")
	}
	if s.run == nil {
		return fmt.Errorf("runner is required")
	}
	sched, err := parseJobSchedule(spec, s.loc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return fmt.Errorf("cron store is closed")
	}
	var rt *jobRuntime
	for _, existing := range s.jobs {
		if existing.spec.Name == spec.Name {
			rt = existing
			break
		}
	}
	if rt != nil {
		if s.engine != nil && rt.entryID != 0 {
			s.engine.Remove(rt.entryID)
			rt.entryID = 0
		}
		rt.spec, rt.schedule, rt.removed = spec, sched, false
	} else {
		rt = &jobRuntime{spec: spec, schedule: sched, status: JobStatus{Name: spec.Name}}
		s.jobs = append(s.jobs, rt)
	}
	if err := s.upsertJobLocked(rt); err != nil {
		s.mu.Unlock()
		return err
	}
	engine, runCtx := s.engine, s.runCtx
	if engine != nil && runCtx != nil && runCtx.Err() == nil {
		j := rt
		j.entryID = engine.Schedule(j.schedule, cronv3.FuncJob(func() { s.tryStart(runCtx, j) }))
	}
	s.mu.Unlock()
	if spec.Immediate && engine != nil && runCtx != nil && runCtx.Err() == nil {
		s.tryStart(runCtx, rt)
	}
	return nil
}

// Unregister stops scheduling and deletes a job by name.
func (s *Service) Unregister(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("job name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("cron store is closed")
	}
	for i, rt := range s.jobs {
		if rt.spec.Name == name {
			rt.removed = true
			if s.engine != nil && rt.entryID != 0 {
				s.engine.Remove(rt.entryID)
				rt.entryID = 0
			}
			s.jobs = append(s.jobs[:i], s.jobs[i+1:]...)
			break
		}
	}
	_, err := s.db.Exec(`DELETE FROM jobs WHERE name = ?`, name)
	return err
}

// Run starts the cron engine until ctx is cancelled, then waits for in-flight jobs and returns nil.
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("cron service already running")
	}
	if ctx.Err() != nil {
		s.mu.Unlock()
		return nil
	}
	// Evaluate unspecified and CRON_TZ=Local schedules in the process local zone.
	// Config.Location is applied only to schedules that do not name a timezone.
	engine := cronv3.New(cronv3.WithLocation(time.Local), cronv3.WithLogger(cronv3.DiscardLogger))
	s.started = true
	s.engine = engine
	s.runCtx = ctx
	initial := append([]*jobRuntime(nil), s.jobs...)
	for _, job := range initial {
		j := job
		j.entryID = engine.Schedule(j.schedule, cronv3.FuncJob(func() { s.tryStart(ctx, j) }))
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.engine = nil
		s.runCtx = nil
		s.started = false
		s.mu.Unlock()
	}()

	for _, job := range initial {
		if job.spec.Immediate {
			s.tryStart(ctx, job)
		}
	}
	if ctx.Err() != nil {
		s.mu.Lock()
		s.engine = nil
		s.runCtx = nil
		s.mu.Unlock()
		s.wg.Wait()
		_ = s.persist()
		return nil
	}
	engine.Start()

	var syncWG sync.WaitGroup
	if s.syncEvery > 0 {
		syncWG.Add(1)
		go func() { defer syncWG.Done(); s.syncLoop(ctx) }()
	}
	<-ctx.Done()
	stopped := engine.Stop()
	s.mu.Lock()
	s.engine = nil
	s.runCtx = nil
	s.mu.Unlock()
	<-stopped.Done()
	s.wg.Wait()
	syncWG.Wait()
	_ = s.persist()
	return nil
}

func (s *Service) syncLoop(ctx context.Context) {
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

func (s *Service) tryStart(ctx context.Context, job *jobRuntime) {
	s.mu.Lock()
	if ctx.Err() != nil || job.removed || s.engine == nil {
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
	spec := cloneJob(job.spec)
	s.wg.Add(1)
	s.mu.Unlock()
	_ = s.persist()
	if ctx.Err() != nil {
		s.mu.Lock()
		job.running, job.status.Running, job.status.LastTrigger = false, false, prevTrigger
		s.mu.Unlock()
		s.wg.Done()
		_ = s.persist()
		return
	}
	go s.invoke(ctx, job, spec)
}

func (s *Service) invoke(ctx context.Context, job *jobRuntime, spec JobSpec) {
	defer s.wg.Done()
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

func (s *Service) call(ctx context.Context, spec JobSpec) (err error) {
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
