package service

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

func (s *Service) persist() error {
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

func (s *Service) syncJobs(jobs []JobSpec) error {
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

func (s *Service) upsertJobLocked(rt *jobRuntime) error {
	payload, err := json.Marshal(rt.spec.Payload)
	if err != nil {
		return err
	}
	imm := 0
	if rt.spec.Immediate {
		imm = 1
	}
	_, err = s.db.Exec(`INSERT INTO jobs (name, interval_ns, schedule, immediate, payload, last_run, last_finish, next_run, last_error, skip_count) VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET interval_ns=excluded.interval_ns, schedule=excluded.schedule, immediate=excluded.immediate, payload=excluded.payload, next_run=excluded.next_run`,
		rt.spec.Name, int64(rt.spec.Interval), rt.spec.Schedule, imm, string(payload), fmtTime(rt.status.LastTrigger), fmtTime(rt.status.LastFinish), nextRun(rt), rt.status.LastError, rt.status.SkipCount)
	return err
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
