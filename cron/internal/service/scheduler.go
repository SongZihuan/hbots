package service

import (
	"context"
	"database/sql"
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
	running  bool
	done     chan struct{}
}

type Service struct {
	db        *sql.DB
	syncEvery time.Duration
	loc       *time.Location
	run       Runner
	onError   func(JobSpec, error)
	mu        sync.Mutex
	jobs      []*jobRuntime
	started   bool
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
	s := &Service{db: db, syncEvery: cfg.SyncInterval, loc: loc, run: cfg.Runner, onError: cfg.OnError}
	if err := s.syncJobs(cfg.Jobs); err != nil {
		_ = db.Close()
		return nil, err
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

// Run starts the cron engine until ctx is cancelled, then waits for in-flight jobs and returns nil.
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("cron service already running")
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

func (s *Service) invoke(ctx context.Context, job *jobRuntime, spec JobSpec, done chan struct{}) {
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

func (s *Service) waitIdle(job *jobRuntime) {
	s.mu.Lock()
	done := job.done
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}
