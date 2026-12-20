package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/config"
	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	authbinding "github.com/SongZihuan/hbots/botgate/plugins/auth"
	channelbinding "github.com/SongZihuan/hbots/botgate/plugins/channel"
	cronbinding "github.com/SongZihuan/hbots/botgate/plugins/cron"
	envbinding "github.com/SongZihuan/hbots/botgate/plugins/env"
	httpbinding "github.com/SongZihuan/hbots/botgate/plugins/http"
	kvbinding "github.com/SongZihuan/hbots/botgate/plugins/kv"
	workbinding "github.com/SongZihuan/hbots/botgate/plugins/work"
)

var (
	botSecrets   = map[string]string{"token": "bg_bot_7f3a9c"}
	humanSecrets = map[string]string{"token": "bg_human_4e8d2b"}
)

func bootTestInstance(t *testing.T, cfg engine.Config, plugins ...plugin.Plugin) (*app.App, context.CancelFunc) {
	t.Helper()
	inst, err := app.New(cfg, plugins...)
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := inst.Start(ctx); err != nil {
		cancel()
		_ = inst.Close()
		t.Fatalf("inst.Start failed: %v", err)
	}
	return inst, func() {
		cancel()
		_ = inst.Close()
	}
}

func newSeededAuth(t *testing.T, dbPath string, sources ...authbinding.IdentitySource) *authbinding.Binding {
	t.Helper()
	b := authbinding.New(dbPath, sources...)
	if err := b.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed auth defaults: %v", err)
	}
	return b
}

func TestEndToEndCommandAndQueryCoreWithChannelBinding(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	worksDBPath := filepath.Join(tmp, "works.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	writeTestPipelines(t, pipeDir)
	authB := newSeededAuth(t, authDBPath)

	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, authB, workbinding.New(worksDBPath), channelbinding.New(inboxDBPath))
	defer cleanup()

	// Invoking query via Command must fail with ErrInvalidKind.
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "auth.me",
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrInvalidKind) {
		t.Fatalf("expected ErrInvalidKind when invoking query via Command, got %v", err)
	}

	// Sync command with guard auth verification.
	echoRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "quick-echo",
		Inputs:       map[string]any{"text": "ping"},
		Secrets:      botSecrets,
	})
	if err != nil || echoRes.Status != gate.RunCompleted {
		t.Fatalf("quick-echo failed: res=%#v err=%v", echoRes, err)
	}
	if echoRes.Output["message"] != "echo from sales-bot: ping" {
		t.Fatalf("unexpected echo output: %#v", echoRes.Output)
	}

	// Unauthenticated request fails at guard stage.
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "quick-echo",
		Inputs:       map[string]any{"text": "no-auth"},
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied without token, got %v", err)
	}

	// auth.update + auth.me via plugins/auth.
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "auth.update",
		Inputs:       map[string]any{"webhook_url": "https://bot.internal/hook"},
		Secrets:      botSecrets,
	}); err != nil {
		t.Fatalf("auth.update failed: %v", err)
	}
	meRes, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "auth.me",
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("auth.me failed: %v", err)
	}
	gotID, _ := meRes.Output["identity"].(map[string]any)
	gotChCfg, _ := gotID["channel_config"].(map[string]any)
	if gotID == nil || gotChCfg["webhook_url"] != "https://bot.internal/hook" {
		t.Fatalf("expected updated webhook_url, got %#v", meRes.Output)
	}

	// Async approval workflow.
	noticeRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "send-notice",
		Inputs:       map[string]any{"to": "alice@example.com", "subject": "Q4 Proposal", "body": "Please review"},
		Secrets:      botSecrets,
	})
	if err != nil || noticeRes.Status != gate.RunPending {
		t.Fatalf("send-notice failed: res=%#v err=%v", noticeRes, err)
	}

	work := waitForWork(t, inst.Gate, humanSecrets, 5*time.Second)
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "work.reply",
		Inputs:       map[string]any{"work_id": work.ID, "decision": "approve", "comment": "LGTM"},
		Secrets:      humanSecrets,
	}); err != nil {
		t.Fatalf("work.reply failed: %v", err)
	}

	waitForInboxKind(t, inst.Gate, botSecrets, "run_completed", 5*time.Second)
}

func TestDurableRestartRecovery(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	worksDBPath := filepath.Join(tmp, "works.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	writeTestPipelines(t, pipeDir)
	auth1 := newSeededAuth(t, authDBPath)

	inst1, cleanup1 := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, auth1, workbinding.New(worksDBPath), channelbinding.New(inboxDBPath))

	if _, err := inst1.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "send-notice",
		Inputs:       map[string]any{"to": "bob@example.com", "subject": "Survive Restart", "body": "Hi"},
		Secrets:      botSecrets,
	}); err != nil {
		cleanup1()
		t.Fatalf("send-notice failed: %v", err)
	}
	work := waitForWork(t, inst1.Gate, humanSecrets, 5*time.Second)

	if _, err := inst1.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "conditional-followup",
		Inputs:       map[string]any{"wait_duration": "10m", "thread_id": "th_99"},
		Secrets:      botSecrets,
	}); err != nil {
		cleanup1()
		t.Fatalf("conditional-followup failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !inst1.Engine.Workflow.HasEventWatch(ctx, "webhook.customer_replied", "th_99") {
		time.Sleep(30 * time.Millisecond)
	}
	cleanup1()

	// Reboot a fresh instance on the same SQLite files.
	auth2 := authbinding.New(authDBPath)
	inst2, cleanup2 := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, auth2, workbinding.New(worksDBPath), channelbinding.New(inboxDBPath))
	defer cleanup2()

	if _, err := inst2.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "work.reply",
		Inputs:       map[string]any{"work_id": work.ID, "decision": "approve", "comment": "Approved after restart"},
		Secrets:      humanSecrets,
	}); err != nil {
		t.Fatalf("work.reply after restart failed: %v", err)
	}
	waitForInboxKind(t, inst2.Gate, botSecrets, "run_completed", 5*time.Second)

	emitRes, err := inst2.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "event.emit",
		Inputs:       map[string]any{"event": "webhook.customer_replied", "match_key": "th_99", "payload": map[string]any{"text": "hi"}},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("event.emit failed: %v", err)
	}
	if matched, _ := emitRes.Output["matched"].(int64); matched != 1 {
		t.Fatalf("expected 1 matched waiting run after restart, got %#v", emitRes.Output)
	}
	waitForInboxKind(t, inst2.Gate, botSecrets, "run_cancelled", 5*time.Second)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCronHTTPKVAndChannelBindings(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	cronDBPath := filepath.Join(tmp, "cron.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	kvDBPath := filepath.Join(tmp, "kv.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}

	var calls atomic.Int32
	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := calls.Add(1)
			tag := "v1.0.0"
			if n >= 3 {
				tag = "v1.1.0"
			}
			body, _ := json.Marshal(map[string]string{"tag_name": tag})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(string(body))),
			}, nil
		}),
	}

	watchStar := `pipeline(
    name = "watch-mock-release",
    kind = "command",
    mode = "async",
    inputs = {"repo": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    repo = inputs["repo"]
    resp = env.http.get(url = "https://mock.github/repos/%s/releases/latest" % repo)
    tag = resp["json"]["tag_name"]
    cursor_key = "gh_release_%s" % repo
    prev = env.kv.get(key = cursor_key)
    if prev.get("found") and prev.get("value") == tag:
        return {"changed": False, "tag": tag}
    env.kv.set(key = cursor_key, value = tag)
    env.channel.send(to = actor, kind = "new_release", payload = {"tag": tag})
    return {"changed": True, "tag": tag}
`
	if err := os.WriteFile(filepath.Join(pipeDir, "watch-mock-release.star"), []byte(watchStar), 0o644); err != nil {
		t.Fatalf("write watch-mock-release.star: %v", err)
	}
	writePluginPipelines(t, pipeDir)

	authB := newSeededAuth(t, authDBPath)
	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, authB, httpbinding.New(mockHTTP), kvbinding.New(kvDBPath), cronbinding.New(cronDBPath, 200*time.Millisecond), channelbinding.New(inboxDBPath))
	defer cleanup()

	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "cron.create",
		Inputs: map[string]any{
			"pipeline": "watch-mock-release",
			"cron":     "@every 1s",
			"inputs":   map[string]any{"repo": "cli/cli"},
		},
		Secrets: botSecrets,
	}); err != nil {
		t.Fatalf("cron.create failed: %v", err)
	}

	waitForInboxCount(t, inst.Gate, botSecrets, 2, 8*time.Second)
}

type mockOPBinding struct {
	vars    map[string]string
	secrets map[string]string
}

func (m *mockOPBinding) Name() string { return "op" }
func (m *mockOPBinding) Register(r plugin.Registrar) error {
	r.RegisterVarProvider("op", mapProvider(m.vars))
	r.RegisterSecretProvider("op", mapProvider(m.secrets))
	return nil
}

type mapProvider map[string]string

func (p mapProvider) Get(_ context.Context, key string) (string, error) {
	v, ok := p[key]
	if !ok {
		return "", gate.ErrNotFound
	}
	return v, nil
}

func TestNamespacedVarsAndOpaqueSecretZeroLeak(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}

	var seenAuthHeader atomic.Value
	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenAuthHeader.Store(r.Header.Get("Authorization"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			}, nil
		}),
	}

	t.Setenv("TEST_PUBLIC_URL", "https://api.internal/deploy")
	t.Setenv("TEST_API_SECRET", "super-secret-env-value")

	script := `pipeline(
    name = "secret-check",
    kind = "command",
    mode = "sync",
)

def guard(ctx, inputs):
    return True

def run(ctx, inputs, env):
    url = ctx.var("TEST_PUBLIC_URL")
    op_region = ctx.var("op", "region")
    tok = ctx.secret("op", "gh_token")
    hdr = ctx.secret_format("Bearer {}", tok)
    env.http.post(url = url, headers = {"Authorization": hdr}, json = {"region": op_region})
    return {
        "region": op_region,
        "str_tok": str(tok),
        "raw_tok": tok,
        "raw_hdr": hdr,
    }
`
	if err := os.WriteFile(filepath.Join(pipeDir, "secret-check.star"), []byte(script), 0o644); err != nil {
		t.Fatalf("write secret-check.star: %v", err)
	}

	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, envbinding.New(""), httpbinding.New(mockHTTP), &mockOPBinding{
		vars:    map[string]string{"region": "ap-southeast-1"},
		secrets: map[string]string{"gh_token": "ghp_real_top_secret"},
	})
	defer cleanup()

	res, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "secret-check",
	})
	if err != nil {
		t.Fatalf("secret-check failed: %v", err)
	}
	if got, _ := seenAuthHeader.Load().(string); got != "Bearer ghp_real_top_secret" {
		t.Fatalf("expected unwrapped Authorization header, got %q", got)
	}
	rawJSON, _ := json.Marshal(res.Output)
	if strings.Contains(string(rawJSON), "ghp_real_top_secret") {
		t.Fatalf("secret leaked in pipeline output: %s", string(rawJSON))
	}
}

type loopBackBinding struct {
	gate gate.Gate
}

func (b *loopBackBinding) Name() string { return "loopback" }
func (b *loopBackBinding) Register(r plugin.Registrar) error {
	b.gate = r.Host().Gate()
	r.RegisterStep(&loopBackStep{gate: b.gate})
	return nil
}

type loopBackStep struct {
	gate gate.Gate
}

func (s *loopBackStep) Type() string { return "loopback.invoke" }
func (s *loopBackStep) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: false, Modes: plugin.StepBoth}
}
func (s *loopBackStep) Execute(ctx context.Context, step gate.StepSpec, _ *plugin.StepState) (map[string]any, error) {
	target, _ := step.Config["pipeline"].(string)
	res, err := s.gate.Command(ctx, gate.ExecuteRequest{PipelineName: target})
	if err != nil {
		return nil, err
	}
	return map[string]any{"run_id": res.RunID, "status": string(res.Status)}, nil
}

func TestSubPipelineCompositionAndCallLimits(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	kvDBPath := filepath.Join(tmp, "kv.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}

	subFiles := map[string]string{
		"child-query.star": `pipeline(name = "child-query", kind = "query")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    rec = env.kv.get(key = inputs["key"])
    return {"value": rec["value"], "found": rec["found"]}
`,
		"child-sync.star": `pipeline(name = "child-sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    env.kv.set(key = inputs["key"], value = inputs["value"])
    return {"saved": inputs["value"]}
`,
		"child-async.star": `pipeline(name = "child-async", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    q = ctx.query("child-query", {"key": inputs["key"]})
    env.channel.send(to = actor, kind = "child_async_done", payload = {"val": q["value"]})
    return {"val": q["value"]}
`,
		"parent-sync.star": `pipeline(name = "parent-sync", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs):
    w = ctx.command("child-sync", {"key": "k1", "value": inputs["val"]})
    q = ctx.query("child-query", {"key": "k1"})
    a = ctx.command("child-async", {"key": "k1"})
    return {"sync_cmd": w, "query": q, "async_cmd": a}
`,
		"recur-a.star": `pipeline(name = "recur-a", kind = "query")
def guard(ctx, inputs): return True
def run(ctx, inputs):
    return ctx.query("recur-b", inputs)
`,
		"recur-b.star": `pipeline(name = "recur-b", kind = "query")
def guard(ctx, inputs): return True
def run(ctx, inputs):
    return ctx.query("recur-a", inputs)
`,
		"tight-calls.star": `pipeline(name = "tight-calls", kind = "query", max_calls = 2)
def guard(ctx, inputs): return True
def run(ctx, inputs, env):
    env.kv.get(key = "a")
    env.kv.get(key = "b")
    env.kv.get(key = "c")
    return {"ok": True}
`,
		"try-bypass-ceiling.star": `pipeline(name = "try-bypass-ceiling", kind = "query", max_depth = -1)
def guard(ctx, inputs): return True
def run(ctx, inputs):
    return ctx.query("recur-a", {})
`,
		"step-loop.star": `pipeline(name = "step-loop", kind = "command", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs, env):
    return env.loopback.invoke(pipeline = "step-loop")
`,
	}
	for name, content := range subFiles {
		if err := os.WriteFile(filepath.Join(pipeDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writePluginPipelines(t, pipeDir)

	authB := newSeededAuth(t, authDBPath)
	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
		CallLimits:      gate.CallLimits{MaxDepth: 4, MaxCalls: -1},
	}, authB, kvbinding.New(kvDBPath), channelbinding.New(inboxDBPath), &loopBackBinding{})
	defer cleanup()

	res, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "parent-sync",
		Inputs:       map[string]any{"val": "hello-sub"},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("parent-sync failed: %v", err)
	}
	qOut, _ := res.Output["query"].(map[string]any)
	if qOut["value"] != "hello-sub" {
		t.Fatalf("expected child-query value 'hello-sub', got %#v", res.Output)
	}
	asyncOut, _ := res.Output["async_cmd"].(map[string]any)
	if asyncOut["status"] != string(gate.RunPending) || asyncOut["run_id"] == "" {
		t.Fatalf("expected pending async child result, got %#v", asyncOut)
	}
	waitForInboxKind(t, inst.Gate, botSecrets, "child_async_done", 5*time.Second)

	if _, err := inst.Gate.Query(ctx, gate.ExecuteRequest{PipelineName: "recur-a"}); !errors.Is(err, gate.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded on recur-a, got %v", err)
	}
	if _, err := inst.Gate.Query(ctx, gate.ExecuteRequest{PipelineName: "try-bypass-ceiling"}); !errors.Is(err, gate.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded when trying to bypass ceiling, got %v", err)
	}
	if _, err := inst.Gate.Query(ctx, gate.ExecuteRequest{PipelineName: "tight-calls"}); !errors.Is(err, gate.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded on tight-calls, got %v", err)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{PipelineName: "step-loop"}); !errors.Is(err, gate.ErrCallLimitExceeded) {
		t.Fatalf("expected ErrCallLimitExceeded on step-loop, got %v", err)
	}
}

type mockOIDCSource struct {
	tokens map[string]*authbinding.Identity
}

func (m *mockOIDCSource) Name() string { return "oidc:okta" }
func (m *mockOIDCSource) Verify(_ context.Context, token string) (*authbinding.Identity, error) {
	if id, ok := m.tokens[token]; ok {
		cp := *id
		return &cp, nil
	}
	return nil, gate.ErrUnauthorized
}

type revocableAttestationBinding struct {
	revoked      atomic.Bool
	gotRunnerTok atomic.Value
	gotExtTok    atomic.Value
}

func (b *revocableAttestationBinding) Name() string { return "enterprise" }
func (b *revocableAttestationBinding) Register(r plugin.Registrar) error {
	r.RegisterSecretProvider("attestation", b)
	r.RegisterStep(&enterpriseStep{b: b, stepType: "enterprise.approve"})
	r.RegisterStep(&enterpriseStep{b: b, stepType: "enterprise.devops_trigger"})
	return nil
}
func (b *revocableAttestationBinding) Get(_ context.Context, key string) (string, error) {
	if b.revoked.Load() {
		return "", errors.New("attestation key has been revoked")
	}
	return "live-ext-attestation:" + key, nil
}

type enterpriseStep struct {
	b        *revocableAttestationBinding
	stepType string
}

func (s *enterpriseStep) Type() string { return s.stepType }
func (s *enterpriseStep) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: false, Modes: plugin.StepBoth}
}
func (s *enterpriseStep) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	switch s.stepType {
	case "enterprise.approve":
		state.SetRunVar("approval_status", "approved")
		state.SetRunSecret("approval_jwt", "runner-jwt-for-"+state.Run.ID)
		return map[string]any{"key": "att-1"}, nil
	case "enterprise.devops_trigger":
		resolved, err := plugin.ResolveSecrets(ctx, step.Config, state.Secrets)
		if err != nil {
			return nil, err
		}
		cfg, _ := resolved.(map[string]any)
		if v, ok := cfg["runner_tok"].(string); ok {
			s.b.gotRunnerTok.Store(v)
		}
		if v, ok := cfg["ext_tok"].(string); ok {
			s.b.gotExtTok.Store(v)
		}
		return map[string]any{"triggered": true}, nil
	}
	return map[string]any{}, nil
}

func TestFederatedIdentityAndMultiStageAsyncWorkflow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}

	files := map[string]string{
		"role-only-query.star": `pipeline(
    name = "role-only-query",
    kind = "query",
)
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "ops-approver")
    return True
def run(ctx, inputs):
    return {"who": ctx.var("runner", "actor_id"), "name": ctx.var("runner", "actor_name")}
`,
		"staged-deploy.star": `pipeline(
    name = "staged-deploy",
    kind = "command",
    mode = "async",
)

def guard_preflight(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("target") == "prod", "only prod target supported")
    return True

def run_request(ctx, inputs, env):
    res = env.enterprise.approve()
    ctx.set_var("att_key", res["key"])
    evt = ctx.wait_event(event = "deploy.go", match_key = inputs["ticket"], timeout = "5s")
    return {"evt": evt}

def guard_deploy(ctx, inputs):
    ctx.assert(ctx.var("runner", "approval_status") == "approved", "missing approval")
    return True

def run_deploy(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    att_key = ctx.var("runner", "att_key")
    env.enterprise.devops_trigger(
        runner_tok = ctx.secret("runner", "approval_jwt"),
        ext_tok = ctx.secret("attestation", att_key),
    )
    env.channel.send(to = actor, kind = "deploy_done", payload = {"ok": True})
    return {"deployed": True}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(pipeDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writePluginPipelines(t, pipeDir)

	oidc := &mockOIDCSource{
		tokens: map[string]*authbinding.Identity{
			"oidc_tok_alice_v1": {
				Source:     "oidc:okta",
				ExternalID: "00u-alice",
				Name:       "Alice",
				Roles:      []string{"ops-approver"},
			},
			"oidc_tok_alice_renamed": {
				Source:     "oidc:okta",
				ExternalID: "00u-alice",
				Name:       "Alice Zhang",
				Roles:      []string{"ops-approver"},
			},
		},
	}
	authB := newSeededAuth(t, authDBPath, oidc)
	ent := &revocableAttestationBinding{}

	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, authB, channelbinding.New(inboxDBPath), ent)
	defer cleanup()

	// 1. Federated Human verified directly inside guard via plugins/auth (zero user logic in Core).
	q1, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "role-only-query",
		Secrets:      map[string]string{"token": "oidc_tok_alice_v1"},
	})
	if err != nil {
		t.Fatalf("oidc v1 query failed: %v", err)
	}
	q2, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "role-only-query",
		Secrets:      map[string]string{"token": "oidc_tok_alice_renamed"},
	})
	if err != nil {
		t.Fatalf("oidc v2 query failed: %v", err)
	}
	if q1.Output["who"] != q2.Output["who"] {
		t.Fatalf("expected immutable deduplicated ID across rename, got %v vs %v", q1.Output["who"], q2.Output["who"])
	}
	if q2.Output["name"] != "Alice Zhang" {
		t.Fatalf("expected refreshed name 'Alice Zhang', got %v", q2.Output["name"])
	}

	// Local Bot without ops-approver role is denied at guard.
	if _, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "role-only-query",
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied for sales-bot on role-only-query, got %v", err)
	}

	// 2. Async pre-flight guard rejects invalid input synchronously (fail-fast).
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "staged-deploy",
		Inputs:       map[string]any{"target": "staging", "ticket": "t0"},
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("expected synchronous ErrGuardDenied on preflight guard, got %v", err)
	}

	// 3. Valid async multi-stage run.
	res, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "staged-deploy",
		Inputs:       map[string]any{"target": "prod", "ticket": "t1"},
		Secrets:      botSecrets,
	})
	if err != nil || res.Status != gate.RunPending {
		t.Fatalf("expected pending async staged-deploy, got res=%#v err=%v", res, err)
	}
	runRecord, err := inst.Engine.Store.GetRun(ctx, res.RunID)
	if err != nil || runRecord.ActorID != "sales-bot" {
		t.Fatalf("expected run audit ActorID='sales-bot' from guard vars.runner, got %#v err=%v", runRecord, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !inst.Engine.Workflow.HasEventWatch(ctx, "deploy.go", "t1") {
		time.Sleep(30 * time.Millisecond)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "event.emit",
		Inputs:       map[string]any{"event": "deploy.go", "match_key": "t1", "payload": map[string]any{"go": true}},
		Secrets:      botSecrets,
	}); err != nil {
		t.Fatalf("emit deploy.go failed: %v", err)
	}
	waitForInboxKind(t, inst.Gate, botSecrets, "deploy_done", 5*time.Second)

	if got, _ := ent.gotRunnerTok.Load().(string); got != "runner-jwt-for-"+res.RunID {
		t.Fatalf("expected runner secret unwrapped in run_deploy, got %q", got)
	}
	if got, _ := ent.gotExtTok.Load().(string); got != "live-ext-attestation:att-1" {
		t.Fatalf("expected external attestation secret unwrapped in run_deploy, got %q", got)
	}

	// 4. Mid-flight revocation of external attestation secret aborts run_deploy.
	res2, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "staged-deploy",
		Inputs:       map[string]any{"target": "prod", "ticket": "t2"},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("start staged-deploy t2 failed: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !inst.Engine.Workflow.HasEventWatch(ctx, "deploy.go", "t2") {
		time.Sleep(30 * time.Millisecond)
	}
	ent.revoked.Store(true)
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "event.emit",
		Inputs:       map[string]any{"event": "deploy.go", "match_key": "t2", "payload": map[string]any{"go": true}},
		Secrets:      botSecrets,
	}); err != nil {
		t.Fatalf("emit deploy.go t2 failed: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	var failedRun *gate.Run
	for time.Now().Before(deadline) {
		failedRun, err = inst.Engine.Store.GetRun(ctx, res2.RunID)
		if err == nil && failedRun != nil && failedRun.Status == gate.RunFailed {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if err != nil || failedRun == nil || failedRun.Status != gate.RunFailed || !strings.Contains(failedRun.Error, "revoked") {
		t.Fatalf("expected run t2 to fail with revocation error, got run=%#v err=%v", failedRun, err)
	}
}

func writeTestPipelines(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}
	files := map[string]string{
		"quick-echo.star": `pipeline(name = "quick-echo", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs):
    actor = ctx.var("runner", "actor_id")
    msg = "echo from %s: %s" % (actor, inputs.get("text", ""))
    ctx.log(msg)
    return {"message": msg}
`,
		"send-notice.star": `pipeline(name = "send-notice", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["sales-bot", "ops-lead"])
    return True
def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    w = env.work.create(assignee = "ops-lead", prompt = "approve", fields = {"decision": "string", "comment": "string"}, timeout = "2h")
    env.channel.send(to = "ops-lead", kind = "work_assigned", payload = {"work_id": w["work_id"]})
    reply = ctx.wait_event(event = "work.replied", match_key = w["work_id"], timeout = "2h")
    if reply == None or reply.get("decision") != "approve":
        env.channel.send(to = actor, kind = "run_cancelled", payload = {"reply": reply})
        return {"status": "rejected"}
    ctx.log("[DELIVERED] to=%s subject=%s note=%s" % (inputs["to"], inputs["subject"], reply.get("comment", "")))
    env.channel.send(to = actor, kind = "run_completed", payload = {"comment": reply.get("comment", "")})
    return {"status": "delivered"}
`,
		"conditional-followup.star": `pipeline(name = "conditional-followup", kind = "command", mode = "async")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["sales-bot"])
    return True
def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    evt = ctx.wait_event(event = "webhook.customer_replied", match_key = inputs["thread_id"], timeout = inputs["wait_duration"])
    if evt != None:
        env.channel.send(to = actor, kind = "run_cancelled", payload = {"reason": "cancelled_by_event", "event": evt})
        return {"status": "cancelled"}
    env.channel.send(to = actor, kind = "run_triggered", payload = {"reason": "timeout_reached"})
    return {"status": "triggered"}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writePluginPipelines(t, dir)
}

func writePluginPipelines(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}
	files := map[string]string{
		"auth.me.star": `pipeline(name = "auth.me", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
		"auth.update.star": `pipeline(name = "auth.update", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    kwargs = {"token": ctx.secret("runner", "token")}
    if "name" in inputs:
        kwargs["name"] = inputs["name"]
    if "channel_type" in inputs:
        kwargs["channel_type"] = inputs["channel_type"]
    if "webhook_url" in inputs:
        kwargs["webhook_url"] = inputs["webhook_url"]
    return env.auth.update(**kwargs)
`,
		"work.list.star": `pipeline(name = "work.list", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.work.list(assignee = ctx.var("runner", "actor_id"), all = inputs.get("all", False))
`,
		"work.reply.star": `pipeline(name = "work.reply", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    kwargs = {"assignee": ctx.var("runner", "actor_id"), "work_id": inputs.get("work_id", "")}
    if "reply" in inputs:
        kwargs["reply"] = inputs["reply"]
    res = env.work.reply(**kwargs)
    env.sys.emit_event(
        event = "work.replied",
        match_key = res["work_id"],
        run_id = res["run_id"],
        payload = res["reply"],
    )
    return res
`,
		"inbox.list.star": `pipeline(name = "inbox.list", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.inbox.list(target_id = ctx.var("runner", "actor_id"), after = inputs.get("after", ""), limit = inputs.get("limit", 50))
`,
		"cron.create.star": `pipeline(name = "cron.create", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    kwargs = {
        "pipeline": inputs.get("pipeline", ""),
        "cron": inputs.get("cron", ""),
        "owner": ctx.var("runner", "actor_id"),
    }
    if "inputs" in inputs:
        kwargs["inputs"] = inputs["inputs"]
    return env.cron.create(**kwargs)
`,
		"cron.delete.star": `pipeline(name = "cron.delete", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.cron.delete(schedule_id = inputs.get("schedule_id", ""), owner = ctx.var("runner", "actor_id"))
`,
		"pipeline.list.star": `pipeline(name = "pipeline.list", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`,
		"webhook.emit.star": `pipeline(name = "webhook.emit", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "webhook")
    ev = inputs.get("event", "")
    ctx.assert(ev.startswith("webhook."), "webhook.emit only permits webhook.* events")
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(
        event = inputs.get("event", ""),
        match_key = inputs.get("match_key", ""),
        payload = inputs.get("payload", {}),
    )
`,
		"event.emit.star": `pipeline(name = "event.emit", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(
        event = inputs.get("event", ""),
        match_key = inputs.get("match_key", ""),
        run_id = inputs.get("run_id", ""),
        payload = inputs.get("payload", {}),
    )
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func waitForWork(t *testing.T, g gate.Gate, secrets map[string]string, timeout time.Duration) *workbinding.Work {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		qRes, err := g.Query(context.Background(), gate.ExecuteRequest{
			PipelineName: "work.list",
			Secrets:      secrets,
		})
		if err == nil {
			works, _ := qRes.Output["works"].([]any)
			if len(works) >= 1 {
				if wm, ok := works[0].(map[string]any); ok {
					id, _ := wm["id"].(string)
					return &workbinding.Work{ID: id}
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending work")
	return nil
}

func waitForInboxKind(t *testing.T, g gate.Gate, secrets map[string]string, kind string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		qRes, err := g.Query(context.Background(), gate.ExecuteRequest{
			PipelineName: "inbox.list",
			Secrets:      secrets,
		})
		if err == nil {
			msgs, _ := qRes.Output["messages"].([]any)
			for _, raw := range msgs {
				if m, ok := raw.(map[string]any); ok && m["kind"] == kind {
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for inbox message kind=%q", kind)
}

func waitForInboxCount(t *testing.T, g gate.Gate, secrets map[string]string, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		qRes, err := g.Query(context.Background(), gate.ExecuteRequest{
			PipelineName: "inbox.list",
			Secrets:      secrets,
		})
		if err == nil {
			msgs, _ := qRes.Output["messages"].([]any)
			if len(msgs) >= want {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d inbox messages", want)
}

func TestAppBuildFromLayeredConfig(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	writeTestPipelines(t, pipeDir)

	cfgFile := filepath.Join(tmp, "botgate.yaml")
	yamlContent := "engine:\n" +
		"  db_path: " + filepath.Join(tmp, "botgate.db") + "\n" +
		"  workflows_db_path: " + filepath.Join(tmp, "workflows.db") + "\n" +
		"  pipelines_dir: " + pipeDir + "\n" +
		"  call_limits:\n" +
		"    max_depth: 5\n" +
		"server:\n" +
		"  http:\n" +
		"    addr: \"127.0.0.1:0\"\n" +
		"plugins:\n" +
		"  auth:\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "auth.db") + "\n" +
		"  kv:\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "kv.db") + "\n" +
		"  work:\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "works.db") + "\n" +
		"  channel:\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "inbox.db") + "\n" +
		"  notify:\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "notify.db") + "\n" +
		"  githubflow:\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "githubflow.db") + "\n" +
		"  cron:\n" +
		"    enabled: true\n" +
		"    config:\n" +
		"      db_path: " + filepath.Join(tmp, "cron.db") + "\n" +
		"      sync_interval: 2s\n" +
		"  env:\n" +
		"    config:\n" +
		"      prefix: \"DEMO_\"\n"
	if err := os.WriteFile(cfgFile, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write config yaml: %v", err)
	}

	// Disable cron via --set envelope override, and override worker_name.
	cfg, err := config.Load(app.DefaultConfig(),
		config.WithFile(cfgFile),
		config.WithSetOverrides([]string{
			"engine.worker_name=custom-worker",
			"plugins.cron.enabled=false",
		}),
	)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if cfg.Engine.WorkerName != "custom-worker" {
		t.Fatalf("expected worker_name=custom-worker, got %q", cfg.Engine.WorkerName)
	}
	if cfg.PluginSpecOf("cron").IsEnabled() {
		t.Fatalf("expected cron plugin to be disabled via --set")
	}

	summary, err := app.Init(ctx, cfg)
	if err != nil {
		t.Fatalf("app.Init failed: %v", err)
	}
	if summary.DBPath != filepath.Join(tmp, "botgate.db") {
		t.Fatalf("expected explicit engine.db_path, got %q", summary.DBPath)
	}

	// Seed auth identities explicitly (app.Init stays demo-agnostic).
	authSeeder := authbinding.New(filepath.Join(tmp, "auth.db"))
	if err := authSeeder.SeedDefaults(ctx); err != nil {
		t.Fatalf("auth seed failed: %v", err)
	}
	_ = authSeeder.Close()

	a, err := app.Build(cfg)
	if err != nil {
		t.Fatalf("app.Build failed: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	if err := a.Start(runCtx); err != nil {
		cancel()
		_ = a.Close()
		t.Fatalf("app.Start failed: %v", err)
	}
	defer func() {
		cancel()
		_ = a.Close()
	}()

	// Verify HTTP handler is wired cleanly via app.Server.HTTP.
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	a.Server.HTTP.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /healthz, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Verify seeded auth + built-in pipelines work through app.Gate.
	res, err := a.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "auth.me",
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("auth.me query failed: %v", err)
	}
	ident, _ := res.Output["identity"].(map[string]any)
	if ident == nil || ident["id"] != "sales-bot" {
		t.Fatalf("expected identity.id=sales-bot, got %#v", res.Output)
	}

	// Verify plugin-level self-validation rejects invalid plugin payload (e.g. negative cron sync_interval).
	badCfg, err := config.Load(app.DefaultConfig(),
		config.WithFile(cfgFile),
		config.WithSetOverrides([]string{"plugins.cron.config.sync_interval=-1s"}),
	)
	if err != nil {
		t.Fatalf("load badCfg failed: %v", err)
	}
	if _, err := app.Build(badCfg); err == nil || !strings.Contains(err.Error(), `plugin "cron"`) {
		t.Fatalf("expected cron plugin validation error, got %v", err)
	}

	// Verify unknown plugin name in config fails fast.
	unknownCfg, err := config.Load(app.DefaultConfig(),
		config.WithFile(cfgFile),
		config.WithSetOverrides([]string{"plugins.nonexistent.enabled=true"}),
	)
	if err != nil {
		t.Fatalf("load unknownCfg failed: %v", err)
	}
	if _, err := app.Build(unknownCfg); err == nil || !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("expected unknown plugin error, got %v", err)
	}
}

func TestStage1SecurityHardening(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	cronDBPath := filepath.Join(tmp, "cron.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	writeTestPipelines(t, pipeDir)
	authB := newSeededAuth(t, authDBPath)
	webhookSecrets := map[string]string{"token": "bg_webhook_test_tok"}
	if err := authB.SeedIdentities(ctx, []*authbinding.Identity{
		{
			ID:          "webhook-gateway",
			Source:      "local",
			ExternalID:  "webhook-gateway",
			Name:        "Webhook Gateway",
			Token:       webhookSecrets["token"],
			Roles:       []string{"system", "webhook"},
			ChannelType: "webhook",
		},
	}); err != nil {
		t.Fatalf("seed webhook identity: %v", err)
	}

	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, authB, cronbinding.New(cronDBPath, time.Second), channelbinding.New(inboxDBPath))
	defer cleanup()

	// 1. Direct calls to legacy built-in sys.event.emit / sys.pipeline.list pipelines must fail with ErrNotFound.
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "sys.event.emit",
		Inputs:       map[string]any{"event": "work.replied", "match_key": "x"},
	}); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for sys.event.emit, got %v", err)
	}
	if _, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "sys.pipeline.list",
	}); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for sys.pipeline.list, got %v", err)
	}

	// 2. pipeline.list requires auth and returns loaded .star pipelines.
	if _, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "pipeline.list",
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied for unauthenticated pipeline.list, got %v", err)
	}
	listRes, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "pipeline.list",
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("authenticated pipeline.list failed: %v", err)
	}
	if pipes, _ := listRes.Output["pipelines"].([]any); len(pipes) == 0 {
		t.Fatalf("expected non-empty pipelines from pipeline.list, got %#v", listRes.Output)
	}

	// 3. webhook.emit enforces role=["webhook"] and event.startswith("webhook.").
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "webhook.emit",
		Inputs:       map[string]any{"event": "webhook.customer_replied", "match_key": "th_1"},
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when non-webhook actor calls webhook.emit, got %v", err)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "webhook.emit",
		Inputs:       map[string]any{"event": "work.replied", "match_key": "wrk_1"},
		Secrets:      webhookSecrets,
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when webhook.emit tries non-webhook.* event, got %v", err)
	}

	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "conditional-followup",
		Inputs:       map[string]any{"wait_duration": "10m", "thread_id": "th_sec"},
		Secrets:      botSecrets,
	}); err != nil {
		t.Fatalf("conditional-followup failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !inst.Engine.Workflow.HasEventWatch(ctx, "webhook.customer_replied", "th_sec") {
		time.Sleep(30 * time.Millisecond)
	}
	whRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "webhook.emit",
		Inputs:       map[string]any{"event": "webhook.customer_replied", "match_key": "th_sec", "payload": map[string]any{"ok": true}},
		Secrets:      webhookSecrets,
	})
	if err != nil {
		t.Fatalf("webhook.emit failed: %v", err)
	}
	if matched, _ := whRes.Output["matched"].(int64); matched != 1 {
		t.Fatalf("expected matched=1 from webhook.emit, got %#v", whRes.Output)
	}
	waitForInboxKind(t, inst.Gate, botSecrets, "run_cancelled", 5*time.Second)

	// 4. cron.delete enforces owner verification and ErrNotFound on missing schedule.
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "cron.delete",
		Inputs:       map[string]any{"schedule_id": "sch_missing"},
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing schedule, got %v", err)
	}
	cronRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "cron.create",
		Inputs:       map[string]any{"pipeline": "quick-echo", "cron": "@every 1h", "inputs": map[string]any{"text": "hi"}},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("cron.create failed: %v", err)
	}
	schedID, _ := cronRes.Output["schedule_id"].(string)
	if cronRes.Output["owner"] != "sales-bot" || schedID == "" {
		t.Fatalf("expected owner=sales-bot and schedule_id, got %#v", cronRes.Output)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "cron.delete",
		Inputs:       map[string]any{"schedule_id": schedID},
		Secrets:      humanSecrets,
	}); !errors.Is(err, gate.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when non-owner deletes schedule, got %v", err)
	}
	delRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "cron.delete",
		Inputs:       map[string]any{"schedule_id": schedID},
		Secrets:      botSecrets,
	})
	if err != nil || delRes.Output["deleted"] != schedID {
		t.Fatalf("expected owner cron.delete to succeed, got res=%#v err=%v", delRes, err)
	}
}
