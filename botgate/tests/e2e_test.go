package e2e_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
)

func bootInstance(t *testing.T, cfg botgate.Config, plugins ...contract.Plugin) (*botgate.Instance, context.CancelFunc) {
	t.Helper()
	opts := make([]botgate.Option, 0, len(plugins))
	for _, p := range plugins {
		opts = append(opts, botgate.WithPlugin(p))
	}
	inst, err := botgate.New(cfg, opts...)
	if err != nil {
		t.Fatalf("botgate.New failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()
	return inst, func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("inst.Run returned unexpected error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("inst.Run did not exit after cancel")
		}
		if err := inst.Close(); err != nil {
			t.Errorf("inst.Close failed: %v", err)
		}
	}
}

type mockAuthPlugin struct {
	tokens map[string]string
}

func (p *mockAuthPlugin) Name() string { return "mock-auth" }

func (p *mockAuthPlugin) Register(r contract.Registrar) error {
	r.RegisterStep(&mockAuthVerify{tokens: p.tokens})
	return nil
}

type mockAuthVerify struct{ tokens map[string]string }

func (s *mockAuthVerify) Type() string { return "auth.verify" }
func (s *mockAuthVerify) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s *mockAuthVerify) Execute(ctx context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	raw, err := contract.ResolveSecrets(ctx, step.Config["token"], state.Secrets)
	if err != nil {
		return nil, err
	}
	tok, _ := raw.(string)
	actor, ok := s.tokens[tok]
	if !ok {
		return nil, fmt.Errorf("%w: invalid token", botgate.ErrUnauthorized)
	}
	if state.SetAdmittedActor != nil {
		state.SetAdmittedActor(actor)
	}
	if state.SetRunVar != nil {
		state.SetRunVar("actor_id", actor)
	}
	return map[string]any{"actor_id": actor}, nil
}

type mockKVPlugin struct {
	mu   sync.Mutex
	data map[string]string
}

func newMockKVPlugin() *mockKVPlugin {
	return &mockKVPlugin{data: map[string]string{}}
}

func (p *mockKVPlugin) Name() string { return "mock-kv" }

func (p *mockKVPlugin) Register(r contract.Registrar) error {
	r.RegisterStep(&mockKVStep{store: p, write: false})
	r.RegisterStep(&mockKVStep{store: p, write: true})
	return nil
}

type mockKVStep struct {
	store *mockKVPlugin
	write bool
}

func (s *mockKVStep) Type() string {
	if s.write {
		return "kv.set"
	}
	return "kv.get"
}
func (s *mockKVStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: !s.write, Modes: contract.StepBoth}
}
func (s *mockKVStep) Execute(_ context.Context, step contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	key, _ := step.Config["key"].(string)
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	if s.write {
		val, _ := step.Config["value"].(string)
		s.store.data[key] = val
		return map[string]any{"ok": true, "key": key, "value": val}, nil
	}
	v, ok := s.store.data[key]
	return map[string]any{"found": ok, "value": v}, nil
}

type dynamicSecretProvider struct {
	mu    sync.Mutex
	items map[string]string
}

func (p *dynamicSecretProvider) Get(_ context.Context, key string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.items[key]
	if !ok {
		return "", errors.New("secret revoked")
	}
	return v, nil
}

type secretPlugin struct {
	ns       string
	provider *dynamicSecretProvider
}

func (p *secretPlugin) Name() string { return "mock-secrets" }

func (p *secretPlugin) Register(r contract.Registrar) error {
	r.RegisterSecretProvider(p.ns, p.provider)
	r.RegisterStep(&secretEchoStep{})
	return nil
}

type secretEchoStep struct{}

func (secretEchoStep) Type() string { return "sec.use" }
func (secretEchoStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (secretEchoStep) Execute(ctx context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	resolved, err := contract.ResolveSecrets(ctx, step.Config["value"], state.Secrets)
	if err != nil {
		return nil, err
	}
	s, _ := resolved.(string)
	return map[string]any{"len": len(s), "resolved": s == "live-value"}, nil
}

func TestSyncQueryCommandAndGuardFailClosed(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	writeFiles(t, pipeDir, map[string]string{
		"whoami.star": `pipeline(name = "whoami", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {"actor": ctx.var("runner", "actor_id")}
`,
		"echo.star": `pipeline(name = "echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {"msg": ctx.var("runner", "actor_id") + ":" + inputs.get("text", "")}
`,
		"multi.star": `pipeline(name = "multi", kind = "command", mode = "sync")
def guard_1(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run_1(ctx, inputs, env):
    ctx.set_var("step", "one")
    env.kv.set(key = "k1", value = inputs.get("v", ""))
    return {"step": 1}
def guard_2(ctx, inputs, env):
    ctx.assert(ctx.var("runner", "step") == "one", "step not set")
    return True
def run_2(ctx, inputs, env):
    return env.kv.get(key = "k1")
`,
	})

	kv := newMockKVPlugin()
	auth := &mockAuthPlugin{tokens: map[string]string{"tok-bot": "bot-1"}}
	inst, cleanup := bootInstance(t, botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, auth, kv)
	defer cleanup()

	// Wrong kind must return ErrInvalidKind.
	if _, err := inst.Command(ctx, botgate.ExecuteRequest{
		PipelineName: "whoami",
		Secrets:      map[string]string{"token": "tok-bot"},
	}); !errors.Is(err, botgate.ErrInvalidKind) {
		t.Fatalf("expected ErrInvalidKind, got %v", err)
	}

	// Missing token fails closed at guard.
	if _, err := inst.Query(ctx, botgate.ExecuteRequest{
		PipelineName: "whoami",
	}); !errors.Is(err, botgate.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied, got %v", err)
	}

	// Authorized query.
	q, err := inst.Query(ctx, botgate.ExecuteRequest{
		PipelineName: "whoami",
		Secrets:      map[string]string{"token": "tok-bot"},
	})
	if err != nil || q.Output["actor"] != "bot-1" {
		t.Fatalf("whoami: res=%#v err=%v", q, err)
	}

	// Multi-stage sync command.
	m, err := inst.Command(ctx, botgate.ExecuteRequest{
		PipelineName: "multi",
		Inputs:       map[string]any{"v": "hello"},
		Secrets:      map[string]string{"token": "tok-bot"},
	})
	if err != nil || m.Output["found"] != true || m.Output["value"] != "hello" {
		t.Fatalf("multi: res=%#v err=%v", m, err)
	}
}

func TestAsyncWaitEventWakeupAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	writeFiles(t, pipeDir, map[string]string{
		"waiter.star": `pipeline(name = "waiter", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    ev = ctx.wait_event(event = "approval.done", match_key = inputs["id"], timeout = "10s")
    if ev == None:
        env.kv.set(key = inputs["id"], value = "timeout")
        return {"status": "timeout"}
    env.kv.set(key = inputs["id"], value = ev.get("decision", ""))
    return {"status": "done"}
`,
		"emit.star": `pipeline(name = "emit", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(event = "approval.done", match_key = inputs["id"], payload = {"decision": inputs["decision"]})
`,
	})

	cfg := botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}
	kv := newMockKVPlugin()

	inst1, cleanup1 := bootInstance(t, cfg, kv)
	res, err := inst1.Command(ctx, botgate.ExecuteRequest{
		PipelineName: "waiter",
		Inputs:       map[string]any{"id": "req-1"},
	})
	if err != nil || res.Status != botgate.RunPending {
		t.Fatalf("waiter start: res=%#v err=%v", res, err)
	}
	// Wait until the workflow has parked and persisted its event_watches entry before restarting.
	waitForEventWatch(t, cfg.WorkflowsDBPath, "approval.done", "req-1")
	cleanup1()

	// Reboot with the same SQLite files and emit the wakeup event.
	inst2, cleanup2 := bootInstance(t, cfg, kv)
	defer cleanup2()

	if _, err := inst2.Command(ctx, botgate.ExecuteRequest{
		PipelineName: "emit",
		Inputs:       map[string]any{"id": "req-1", "decision": "approved"},
	}); err != nil {
		t.Fatalf("emit: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		kv.mu.Lock()
		got := kv.data["req-1"]
		kv.mu.Unlock()
		if got == "approved" {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	kv.mu.Lock()
	got := kv.data["req-1"]
	kv.mu.Unlock()
	t.Fatalf("expected waiter to wake after restart and store approved, got %q", got)
}

func TestCallBudgetPreventsRecursionAndFanOut(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	writeFiles(t, pipeDir, map[string]string{
		"recurse.star": `pipeline(name = "recurse", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return ctx.query("recurse", {})
`,
		"fanout.star": `pipeline(name = "fanout", kind = "query", mode = "sync", max_calls = 2)
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    ctx.query("leaf", {})
    ctx.query("leaf", {})
    ctx.query("leaf", {})
    return {"ok": True}
`,
		"leaf.star": `pipeline(name = "leaf", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`,
	})

	inst, cleanup := bootInstance(t, botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
		CallLimits:      botgate.CallLimits{MaxDepth: 3},
	})
	defer cleanup()

	if _, err := inst.Query(ctx, botgate.ExecuteRequest{PipelineName: "recurse"}); !errors.Is(err, botgate.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded on recursion, got %v", err)
	}
	if _, err := inst.Query(ctx, botgate.ExecuteRequest{PipelineName: "fanout"}); !errors.Is(err, botgate.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded on fanout, got %v", err)
	}
}

func TestDynamicSecretRevocationAndHandleRedaction(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	writeFiles(t, pipeDir, map[string]string{
		"use-secret.star": `pipeline(name = "use-secret", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    ref = ctx.secret("vault", "api")
    res = env.sec.use(value = ref)
    return {"handle": str(ref), "resolved": res["resolved"]}
`,
	})

	prov := &dynamicSecretProvider{items: map[string]string{"api": "live-value"}}
	inst, cleanup := bootInstance(t, botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, &secretPlugin{ns: "vault", provider: prov})
	defer cleanup()

	res, err := inst.Query(ctx, botgate.ExecuteRequest{PipelineName: "use-secret"})
	if err != nil {
		t.Fatalf("use-secret: %v", err)
	}
	if res.Output["handle"] != "<secret:vault.api>" || res.Output["resolved"] != true {
		t.Fatalf("unexpected output: %#v", res.Output)
	}

	// Revoke dynamically and verify subsequent resolution fails.
	prov.mu.Lock()
	delete(prov.items, "api")
	prov.mu.Unlock()

	if _, err := inst.Query(ctx, botgate.ExecuteRequest{PipelineName: "use-secret"}); err == nil {
		t.Fatal("expected error after secret revocation")
	}
}

func TestSupervisorRunsBackgroundTask(t *testing.T) {
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	inst, err := botgate.New(botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	})
	if err != nil {
		t.Fatalf("botgate.New: %v", err)
	}
	var started atomic.Bool
	inst.AddBackground("bg", func(ctx context.Context) error {
		started.Store(true)
		<-ctx.Done()
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inst.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !started.Load() {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("background task did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func waitForEventWatch(t *testing.T, wfDBPath, eventName, matchKey string) {
	t.Helper()
	db, err := sql.Open("sqlite", wfDBPath)
	if err != nil {
		t.Fatalf("open workflows db: %v", err)
	}
	defer func() { _ = db.Close() }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM event_watches WHERE event_name = ? AND match_key = ?`, eventName, matchKey).Scan(&count); err == nil && count > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for event_watches row (%s, %s)", eventName, matchKey)
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
