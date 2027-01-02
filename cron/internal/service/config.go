package service

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// storeFileMode 与 maxErrorLen 分别定义数据库文件权限与错误摘要最大长度。
const storeFileMode, maxErrorLen = 0o600, 256

// JobSpec 描述单个定时任务的调度规格与触发载荷。
type JobSpec struct {
	Name      string
	Schedule  string
	Interval  time.Duration
	Immediate bool
	Payload   map[string]any
}

// Runner 执行单次定时任务触发回调；EventSink 与其签名一致。
type Runner func(ctx context.Context, job JobSpec) error

// EventSink 是 [Runner] 的别名，表示相同签名的任务触发回调。
type EventSink = Runner

// Config 配置定时任务调度服务。
type Config struct {
	DBPath       string
	SyncInterval time.Duration
	Location     *time.Location
	Jobs         []JobSpec
	Runner       Runner
	OnError      func(JobSpec, error)
}

// JobStatus 表示单个定时任务的最近运行状态快照。
type JobStatus struct {
	Name        string    `json:"name"`
	LastTrigger time.Time `json:"last_trigger,omitempty"`
	LastFinish  time.Time `json:"last_finish,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	SkipCount   int64     `json:"skip_count"`
	Running     bool      `json:"-"`
}

// Validate 校验定时任务调度配置的不变式。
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
