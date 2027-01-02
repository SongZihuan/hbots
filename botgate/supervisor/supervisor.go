package supervisor

import (
	"context"
	"fmt"
	"log"
	"sync"
)

// TaskFunc 表示一个受托管的后台循环任务，持续运行直至 ctx 被取消或返回致命错误。
type TaskFunc func(ctx context.Context) error

// task 绑定后台任务名称及其执行函数。
type task struct {
	name string
	fn   TaskFunc
}

// Supervisor 统一管理进程内后台循环任务（如插件后台协程），支持集中取消与优雅等待退出。
// 该组件不依赖调度器或任何插件包。
type Supervisor struct {
	mu    sync.Mutex
	tasks []task
	wg    sync.WaitGroup
}

// New 创建一个空的 Supervisor 实例。
func New() *Supervisor {
	return &Supervisor{}
}

// Add 注册一个具名后台循环任务。fn 为 nil 时忽略。
func (s *Supervisor) Add(name string, fn TaskFunc) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.tasks = append(s.tasks, task{name: name, fn: fn})
	s.mu.Unlock()
}

// snapshot 返回当前已注册任务列表的拷贝，避免在持锁期间启动任务。
func (s *Supervisor) snapshot() []task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]task, len(s.tasks))
	copy(out, s.tasks)
	return out
}

// StartAsync 在后台 goroutine 中非阻塞地启动全部已注册任务（常用于测试或嵌入场景）。
func (s *Supervisor) StartAsync(ctx context.Context) {
	for _, t := range s.snapshot() {
		tk := t
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := tk.fn(ctx); err != nil {
				log.Printf("[supervisor:%s] exited with error: %v", tk.name, err)
			}
		}()
	}
}

// Wait 阻塞等待通过 StartAsync 启动的全部任务返回。
// 调用方必须先取消传入 StartAsync 的 context，以便各任务正常退出。
func (s *Supervisor) Wait() {
	s.wg.Wait()
}

// Run 启动全部已注册任务并阻塞，直至 ctx 被取消或任意任务返回错误。
func (s *Supervisor) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	tasks := s.snapshot()
	errCh := make(chan error, len(tasks)+1)

	for _, t := range tasks {
		tk := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := tk.fn(runCtx); err != nil {
				errCh <- fmt.Errorf("task %s: %w", tk.name, err)
				cancel()
			}
		}()
	}

	var fatalErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		fatalErr = err
	}
	cancel()
	wg.Wait()
	return fatalErr
}
