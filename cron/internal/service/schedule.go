package service

import (
	"fmt"
	"strings"
	"time"

	cronv3 "github.com/robfig/cron/v3"
)

// intervalSchedule 将固定时间间隔实现为 cronv3.Schedule。
type intervalSchedule time.Duration

// Next 返回 t 加上固定间隔后的下一次触发时间。
func (d intervalSchedule) Next(t time.Time) time.Time { return t.Add(time.Duration(d)) }

// parseJobSchedule 解析任务的 cron 表达式或固定间隔调度器。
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

// hasExplicitTZ 报告调度表达式是否显式携带 TZ= 或 CRON_TZ= 前缀。
func hasExplicitTZ(spec string) bool {
	return strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=")
}

// checkEvery 校验 @every 表达式的时间间隔合法且大于零。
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
