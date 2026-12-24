package service_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cron "github.com/SongZihuan/hbots/cron/internal/service"
	_ "modernc.org/sqlite"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	if err := (cron.Config{}).Validate(); err == nil {
		t.Fatal("expected empty Config to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", SyncInterval: -time.Second}).Validate(); err == nil {
		t.Fatal("expected negative sync_interval to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db"}).Validate(); err != nil {
		t.Fatalf("valid Config.Validate: %v", err)
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: " ", Interval: time.Second}}}).Validate(); err == nil {
		t.Fatal("expected blank job name to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Interval: 0}}}).Validate(); err == nil {
		t.Fatal("expected empty schedule and non-positive interval to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Schedule: "not a cron"}}}).Validate(); err == nil {
		t.Fatal("expected invalid schedule to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Schedule: "CRON_TZ=Not/AZone 0 9 * * *"}}}).Validate(); err == nil {
		t.Fatal("expected invalid CRON_TZ to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Schedule: "CRON_TZ=UTC"}}}).Validate(); err == nil {
		t.Fatal("expected timezone-only CRON_TZ to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Schedule: "TZ=Asia/Tokyo"}}}).Validate(); err == nil {
		t.Fatal("expected timezone-only TZ to fail Validate")
	}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Schedule: "@every 0s"}}}).Validate(); err == nil {
		t.Fatal("expected non-positive @every duration to fail Validate")
	}
	for _, schedule := range []string{"0 9 * * *", "@hourly", "@every 5m", "CRON_TZ=UTC 0 9 * * *", "CRON_TZ=Asia/Tokyo @hourly", "CRON_TZ=Local 0 9 * * *"} {
		if err := (cron.Config{DBPath: "./data/cron.db", Jobs: []cron.JobSpec{{Name: "poll", Schedule: schedule}}}).Validate(); err != nil {
			t.Fatalf("schedule %q Validate: %v", schedule, err)
		}
	}
	dup := []cron.JobSpec{{Name: "poll", Interval: time.Second}, {Name: "poll", Interval: time.Second}}
	if err := (cron.Config{DBPath: "./data/cron.db", Jobs: dup}).Validate(); err == nil {
		t.Fatal("expected duplicate job names to fail Validate")
	}
}

func TestImmediateAndIntervalTrigger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var immediateHits, delayedHits atomic.Int32
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs: []cron.JobSpec{
			{Name: "boot", Interval: time.Hour, Immediate: true, Payload: map[string]any{"k": "v"}},
			{Name: "tick", Interval: 25 * time.Millisecond},
		},
		Runner: func(_ context.Context, job cron.JobSpec) error {
			switch job.Name {
			case "boot":
				if job.Payload["k"] != "v" {
					t.Errorf("payload = %#v", job.Payload)
				}
				immediateHits.Add(1)
			case "tick":
				delayedHits.Add(1)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool { return immediateHits.Load() >= 1 && delayedHits.Load() >= 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if immediateHits.Load() != 1 {
		t.Fatalf("immediate hits = %d, want 1", immediateHits.Load())
	}
}

func TestEveryScheduleAndIntervalCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var everyHits, intervalHits, preferredHits atomic.Int32
	sched, err := cron.New(cron.Config{
		DBPath:   path,
		Location: time.UTC,
		Jobs: []cron.JobSpec{
			{Name: "every", Schedule: "@every 1s"},
			{Name: "interval", Interval: 25 * time.Millisecond},
			{Name: "prefer", Schedule: "@every 1s", Interval: time.Hour},
		},
		Runner: func(_ context.Context, job cron.JobSpec) error {
			switch job.Name {
			case "every":
				everyHits.Add(1)
			case "interval":
				intervalHits.Add(1)
			case "prefer":
				preferredHits.Add(1)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	waitUntil(t, 5*time.Second, func() bool {
		return everyHits.Load() >= 2 && intervalHits.Load() >= 2 && preferredHits.Load() >= 2
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestCronExpressionLocationAndTimezone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	sched, err := cron.New(cron.Config{
		DBPath:   path,
		Location: tokyo,
		Jobs: []cron.JobSpec{
			{Name: "daily", Schedule: "0 9 * * *"},
			{Name: "hourly", Schedule: "@hourly"},
			{Name: "tokyo", Schedule: "CRON_TZ=Asia/Tokyo 0 9 * * *"},
		},
		Runner: func(context.Context, cron.JobSpec) error { return nil },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, name := range []string{"daily", "hourly", "tokyo"} {
		var schedule, next string
		if err := db.QueryRow(`SELECT schedule, next_run FROM jobs WHERE name = ?`, name).Scan(&schedule, &next); err != nil {
			t.Fatalf("query %s: %v", name, err)
		}
		if schedule == "" || next == "" {
			t.Fatalf("%s schedule=%q next_run=%q", name, schedule, next)
		}
	}
}

func TestImmediateClaimsBeforeFirstIntervalTick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "boot", Interval: 40 * time.Millisecond, Immediate: true}},
		Runner: func(ctx context.Context, _ cron.JobSpec) error {
			if runs.Add(1) == 1 {
				close(started)
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("immediate job did not start")
	}
	if st := jobStatus(sched, "boot"); st.SkipCount != 0 || runs.Load() != 1 {
		t.Fatalf("immediate start raced first tick: runs=%d status=%#v", runs.Load(), st)
	}
	close(release)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestOverlapSkipKeepsConcurrencyAtMostOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var inflight, maxInflight, runs atomic.Int32
	release := make(chan struct{})
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "slow", Interval: 15 * time.Millisecond, Immediate: true}},
		Runner: func(ctx context.Context, _ cron.JobSpec) error {
			n := inflight.Add(1)
			for {
				cur := maxInflight.Load()
				if n <= cur || maxInflight.CompareAndSwap(cur, n) {
					break
				}
			}
			runs.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
			}
			inflight.Add(-1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool {
		st := jobStatus(sched, "slow")
		return runs.Load() == 1 && st.SkipCount >= 2
	})
	if maxInflight.Load() > 1 {
		t.Fatalf("max concurrent runs = %d, want <= 1", maxInflight.Load())
	}
	close(release)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if maxInflight.Load() > 1 {
		t.Fatalf("max concurrent runs after drain = %d, want <= 1", maxInflight.Load())
	}
}

func TestJobErrorIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var badHits, goodHits atomic.Int32
	var mu sync.Mutex
	var seen []string
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs: []cron.JobSpec{
			{Name: "bad", Interval: 20 * time.Millisecond, Immediate: true},
			{Name: "good", Interval: 20 * time.Millisecond, Immediate: true},
		},
		Runner: func(_ context.Context, job cron.JobSpec) error {
			if job.Name == "bad" {
				badHits.Add(1)
				return errors.New("boom")
			}
			goodHits.Add(1)
			return nil
		},
		OnError: func(job cron.JobSpec, err error) {
			mu.Lock()
			seen = append(seen, job.Name+":"+err.Error())
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool { return badHits.Load() >= 2 && goodHits.Load() >= 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	st := jobStatus(sched, "bad")
	if st.LastError == "" {
		t.Fatal("expected last error summary for failed job")
	}
	if jobStatus(sched, "good").LastError != "" {
		t.Fatal("successful job should not keep last error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("expected OnError callback")
	}
}

func TestStatusPersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "poll", Interval: time.Hour, Immediate: true}},
		Runner: func(context.Context, cron.JobSpec) error { return errors.New("temporary") },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	waitUntil(t, 2*time.Second, func() bool {
		st := jobStatus(sched, "poll")
		return !st.LastTrigger.IsZero() && !st.LastFinish.IsZero() && st.LastError != ""
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("store perm = %o, want 0600", info.Mode().Perm())
	}
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		info, err := os.Stat(sidecar)
		if err != nil {
			t.Fatalf("Stat %s: %v", sidecar, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm = %o, want 0600", sidecar, info.Mode().Perm())
		}
	}
	if err := sched.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reloaded, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "poll", Interval: time.Hour}},
		Runner: func(context.Context, cron.JobSpec) error { return nil },
	})
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	t.Cleanup(func() { _ = reloaded.Close() })
	st := jobStatus(reloaded, "poll")
	if st.LastTrigger.IsZero() || st.LastFinish.IsZero() || st.LastError == "" {
		t.Fatalf("reloaded status = %#v", st)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var lastRun, lastError string
	if err := db.QueryRow(`SELECT last_run, last_error FROM jobs WHERE name = ?`, "poll").Scan(&lastRun, &lastError); err != nil {
		t.Fatalf("query jobs: %v", err)
	}
	if lastRun == "" || lastError == "" {
		t.Fatalf("sqlite row last_run=%q last_error=%q", lastRun, lastError)
	}
}

func TestRunCancelGracefulShutdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	started := make(chan struct{})
	finished := make(chan struct{})
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "hold", Interval: time.Hour, Immediate: true}},
		Runner: func(ctx context.Context, _ cron.JobSpec) error {
			close(started)
			<-ctx.Done()
			close(finished)
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful Run returned %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	select {
	case <-finished:
	default:
		t.Fatal("running job was not waited out")
	}
	if st := jobStatus(sched, "hold"); st.LastError != "" {
		t.Fatalf("cancellation recorded as failure: %q", st.LastError)
	}
}

func TestCancelledContextDoesNotStartJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var hits atomic.Int32
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "boot", Interval: time.Hour, Immediate: true}},
		Runner: func(context.Context, cron.JobSpec) error {
			hits.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sched.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("started %d jobs after cancel", hits.Load())
	}
}

func TestShutdownCancelKeepsPriorFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var runs atomic.Int32
	started := make(chan struct{})
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "poll", Interval: 20 * time.Millisecond, Immediate: true}},
		Runner: func(ctx context.Context, _ cron.JobSpec) error {
			n := runs.Add(1)
			if n == 1 {
				return errors.New("boom")
			}
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("second run did not start")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if st := jobStatus(sched, "poll"); st.LastError != "boom" {
		t.Fatalf("prior failure cleared: %#v", st)
	}
}

func TestRunWaitsForErrorCallbackCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	started := make(chan struct{})
	release := make(chan struct{})
	entered := make(chan struct{})
	sched, err := cron.New(cron.Config{
		DBPath: path,
		Jobs:   []cron.JobSpec{{Name: "hold", Interval: time.Hour, Immediate: true}},
		Runner: func(ctx context.Context, _ cron.JobSpec) error {
			close(started)
			<-ctx.Done()
			return errors.New("stopped")
		},
		OnError: func(cron.JobSpec, error) {
			close(entered)
			<-release
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not start")
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("OnError was not called")
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned before cleanup finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cleanup")
	}
}

func waitUntil(t *testing.T, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func jobStatus(sched *cron.Service, name string) cron.JobStatus {
	for _, st := range sched.Status() {
		if st.Name == name {
			return st
		}
	}
	return cron.JobStatus{}
}

func TestDynamicRegisterSelfUnregisterAndTriggerToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cron.db")
	var hits atomic.Int32
	var sched *cron.Service
	var err error
	sched, err = cron.New(cron.Config{
		DBPath: path,
		Runner: func(_ context.Context, job cron.JobSpec) error {
			n := hits.Add(1)
			if n >= 2 {
				return sched.Unregister(job.Name)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sched.Close() })

	if tok := sched.TriggerToken(); tok == "" || !sched.VerifyTriggerToken(tok) || sched.VerifyTriggerToken("wrong") {
		t.Fatalf("unexpected trigger token verification: tok=%q", tok)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()

	if err := sched.Register(cron.JobSpec{
		Name:      "dyn-job",
		Interval:  20 * time.Millisecond,
		Immediate: true,
		Payload:   map[string]any{"pipeline": "demo"},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		return hits.Load() >= 2 && jobStatus(sched, "dyn-job").Name == ""
	})
	before := hits.Load()
	time.Sleep(80 * time.Millisecond)
	if hits.Load() != before {
		t.Fatalf("job kept firing after Unregister: before=%d after=%d", before, hits.Load())
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}
