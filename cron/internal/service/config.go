// Package service implements the in-process scheduled polling service without
// any contract, plugin, botgate, hbots, or sibling subsystem dependencies.
// After ctx is cancelled, Run waits for in-flight jobs and returns nil.
package service

import (
	"context"
	"fmt"
	"strings"
	"time"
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
