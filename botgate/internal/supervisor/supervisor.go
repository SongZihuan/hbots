package supervisor

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// TaskFunc is a managed background loop that runs until ctx is cancelled or a fatal error occurs.
type TaskFunc func(ctx context.Context) error

type task struct {
	name string
	fn   TaskFunc
}

// Supervisor manages in-process background loops (HTTP server, plugin loops, etc.)
// with unified cancellation and graceful shutdown. It has zero dependency on Engine or Plugins.
type Supervisor struct {
	mu      sync.Mutex
	tasks   []task
	wg      sync.WaitGroup
	running map[uint64]struct{}
}

// New creates an empty Supervisor.
func New() *Supervisor {
	return &Supervisor{running: make(map[uint64]struct{})}
}

// Add registers a named background loop to be managed by the Supervisor.
func (s *Supervisor) Add(name string, fn TaskFunc) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.tasks = append(s.tasks, task{name: name, fn: fn})
	s.mu.Unlock()
}

func (s *Supervisor) snapshot() []task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]task, len(s.tasks))
	copy(out, s.tasks)
	return out
}

func (s *Supervisor) enter() {
	id := goroutineID()
	s.mu.Lock()
	s.running[id] = struct{}{}
	s.mu.Unlock()
}

func (s *Supervisor) leave() {
	id := goroutineID()
	s.mu.Lock()
	delete(s.running, id)
	s.mu.Unlock()
}

// InTask reports whether the current goroutine is executing a supervised loop.
func (s *Supervisor) InTask() bool {
	id := goroutineID()
	s.mu.Lock()
	_, ok := s.running[id]
	s.mu.Unlock()
	return ok
}

func (s *Supervisor) runTask(fn TaskFunc, ctx context.Context) error {
	s.enter()
	defer s.leave()
	return fn(ctx)
}

// StartAsync launches all tasks in background goroutines without blocking (used by tests/embedders).
func (s *Supervisor) StartAsync(ctx context.Context) {
	for _, t := range s.snapshot() {
		tk := t
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := s.runTask(tk.fn, ctx); err != nil {
				log.Printf("[supervisor:%s] exited with error: %v", tk.name, err)
			}
		}()
	}
}

// Wait blocks until all StartAsync tasks have returned.
// Callers must cancel the StartAsync context first so plugin lifecycle loops can exit.
func (s *Supervisor) Wait() {
	s.wg.Wait()
}

// Run launches all tasks and blocks until ctx is cancelled or any task returns a fatal error.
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
			if err := s.runTask(tk.fn, runCtx); err != nil {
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

func goroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) < 2 {
		return 0
	}
	id, _ := strconv.ParseUint(fields[1], 10, 64)
	return id
}
