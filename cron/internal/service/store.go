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

// persist 在事务内将全部任务的运行状态回写至 SQLite。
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

// summarize 截断错误文案使其不超过 maxErrorLen。
func summarize(err error) string {
	if msg := err.Error(); len(msg) > maxErrorLen {
		return msg[:maxErrorLen]
	} else {
		return msg
	}
}

// openDB 创建或打开 SQLite 调度数据库并初始化 jobs 表。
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
		`CREATE TABLE IF NOT EXISTS jobs (name TEXT PRIMARY KEY, interval_ns INTEGER NOT NULL, schedule TEXT NOT NULL DEFAULT '', immediate INTEGER NOT NULL, payload TEXT NOT NULL DEFAULT '{}', dynamic INTEGER NOT NULL DEFAULT 0, last_run TEXT NOT NULL DEFAULT '', last_finish TEXT NOT NULL DEFAULT '', next_run TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '', skip_count INTEGER NOT NULL DEFAULT 0)`,
	} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if err := chmodStore(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// chmodStore 收紧 SQLite 主文件与 WAL/SHM 附属文件权限。
func chmodStore(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, storeFileMode); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// syncJobs 将静态配置任务同步入库并加载历史动态任务。
func (s *Service) syncJobs(jobs []JobSpec) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(jobs))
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
		if _, err := tx.Exec(`INSERT INTO jobs (name, interval_ns, schedule, immediate, payload, dynamic, last_run, last_finish, next_run, last_error, skip_count) VALUES (?,?,?,?,?,0,?,?,?,?,?)
			ON CONFLICT(name) DO UPDATE SET interval_ns=excluded.interval_ns, schedule=excluded.schedule, immediate=excluded.immediate, payload=excluded.payload, dynamic=0, next_run=excluded.next_run`,
			spec.Name, int64(spec.Interval), spec.Schedule, imm, string(payload), fmtTime(st.LastTrigger), fmtTime(st.LastFinish), nextRun(rt), st.LastError, st.SkipCount); err != nil {
			_ = tx.Rollback()
			return err
		}
		seen[spec.Name] = struct{}{}
		s.jobs = append(s.jobs, rt)
	}
	rows, err := tx.Query(`SELECT name, interval_ns, schedule, immediate, payload, last_run, last_finish, last_error, skip_count FROM jobs WHERE dynamic = 1 ORDER BY name`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	var dynamicJobs []*jobRuntime
	for rows.Next() {
		var (
			name, schedule, payloadRaw, lastRun, lastFinish, lastErr string
			intervalNS, skipCount                                    int64
			imm                                                      int
		)
		if err := rows.Scan(&name, &intervalNS, &schedule, &imm, &payloadRaw, &lastRun, &lastFinish, &lastErr, &skipCount); err != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			return err
		}
		if _, exists := seen[name]; exists {
			continue
		}
		spec := cloneJob(JobSpec{Name: name, Schedule: schedule, Interval: time.Duration(intervalNS), Immediate: imm != 0})
		if p := strings.TrimSpace(payloadRaw); p != "" && p != "null" {
			if err := json.Unmarshal([]byte(p), &spec.Payload); err != nil {
				_ = rows.Close()
				_ = tx.Rollback()
				return fmt.Errorf("decode dynamic job %q payload: %w", name, err)
			}
		}
		sched, err := parseJobSchedule(spec, s.loc)
		if err != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			return err
		}
		st := JobStatus{Name: spec.Name, LastTrigger: parseTime(lastRun), LastFinish: parseTime(lastFinish), LastError: lastErr, SkipCount: skipCount}
		dynamicJobs = append(dynamicJobs, &jobRuntime{spec: spec, schedule: sched, status: st})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = tx.Rollback()
		return err
	}
	_ = rows.Close()
	for _, rt := range dynamicJobs {
		if _, err := tx.Exec(`UPDATE jobs SET next_run=? WHERE name=?`, nextRun(rt), rt.spec.Name); err != nil {
			_ = tx.Rollback()
			return err
		}
		s.jobs = append(s.jobs, rt)
	}
	return tx.Commit()
}

// upsertJobLocked 在持有锁的情况下将动态任务写入或更新至 jobs 表。
func (s *Service) upsertJobLocked(rt *jobRuntime) error {
	payload, err := json.Marshal(rt.spec.Payload)
	if err != nil {
		return err
	}
	imm := 0
	if rt.spec.Immediate {
		imm = 1
	}
	_, err = s.db.Exec(`INSERT INTO jobs (name, interval_ns, schedule, immediate, payload, dynamic, last_run, last_finish, next_run, last_error, skip_count) VALUES (?,?,?,?,?,1,?,?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET interval_ns=excluded.interval_ns, schedule=excluded.schedule, immediate=excluded.immediate, payload=excluded.payload, dynamic=1, next_run=excluded.next_run`,
		rt.spec.Name, int64(rt.spec.Interval), rt.spec.Schedule, imm, string(payload), fmtTime(rt.status.LastTrigger), fmtTime(rt.status.LastFinish), nextRun(rt), rt.status.LastError, rt.status.SkipCount)
	return err
}

// nextRun 计算任务下一次预期触发时间的 RFC 3339 字符串。
func nextRun(job *jobRuntime) string {
	if job.schedule == nil {
		return ""
	}
	return fmtTime(job.schedule.Next(time.Now()))
}

// fmtTime 将非零时间格式化为 UTC RFC 3339 Nano 字符串。
func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// parseTime 解析持久化时间字符串，失败时返回零值时间。
func parseTime(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}
