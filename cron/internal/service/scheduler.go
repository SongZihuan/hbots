package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	cronv3 "github.com/robfig/cron/v3"
)

// jobRuntime 保存单个定时任务在运行期的规格、调度器、条目 ID 与状态。
type jobRuntime struct {
	spec     JobSpec
	schedule cronv3.Schedule
	status   JobStatus
	entryID  cronv3.EntryID
	running  bool
	removed  bool
}

// Status 返回当前全部已配置任务的运行状态快照。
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

// TriggerToken 返回附加到由 cron 发起执行上的进程内令牌。
func (s *Service) TriggerToken() string {
	if s == nil {
		return ""
	}
	return s.triggerToken
}

// VerifyTriggerToken 使用常量时间比对校验给定的进程内触发令牌。
func (s *Service) VerifyTriggerToken(token string) bool {
	if s == nil || s.triggerToken == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.triggerToken)) == 1
}

// Register 在运行期新增或更新定时任务并持久化至 SQLite。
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

// Unregister 停止调度并从 SQLite 删除指定名称的任务。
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

// Run 启动 cron 调度引擎直到 ctx 被取消，随后等待全部在途任务完成并返回 nil。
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
	// 未指定时区及 CRON_TZ=Local 的表达式使用进程本地时区；
	// Config.Location 仅作用于未声明时区的表达式。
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

// syncLoop 按 SyncInterval 周期性将内存任务状态持久化至 SQLite。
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

// tryStart 防重入地启动一次任务触发；若上次触发仍在运行则累加 SkipCount。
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

// invoke 执行单次任务回调、记录完成时间与错误摘要并释放运行态标志。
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

// call 调用 Runner 并将回调内发生的 panic 转换为错误。
func (s *Service) call(ctx context.Context, spec JobSpec) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("job panic: %v", rec)
		}
	}()
	return s.run(ctx, cloneJob(spec))
}

// cloneJob 规范化名称与调度表达式并浅拷贝载荷映射。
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
