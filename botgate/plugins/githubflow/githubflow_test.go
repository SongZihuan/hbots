package githubflowbinding_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	githubflowbinding "github.com/SongZihuan/hbots/botgate/plugins/githubflow"
)

const leakToken = "ghp_plugin_secret_token_xyz"

type stubResolver struct {
	values map[string]string
}

func (s stubResolver) Get(_ context.Context, namespace, key string) (string, error) {
	if v, ok := s.values[namespace+"."+key]; ok {
		return v, nil
	}
	return "", os.ErrNotExist
}

type fakeGate struct {
	mu       sync.Mutex
	commands []gate.ExecuteRequest
	failNext bool
}

func (g *fakeGate) Command(_ context.Context, req gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failNext {
		g.failNext = false
		return nil, fmt.Errorf("emit unavailable")
	}
	g.commands = append(g.commands, req)
	return &gate.ExecuteResult{Status: gate.RunCompleted, Output: map[string]any{"matched": 1}}, nil
}

func (g *fakeGate) Query(context.Context, gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	return &gate.ExecuteResult{Status: gate.RunCompleted}, nil
}

func (g *fakeGate) snapshot() []gate.ExecuteRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]gate.ExecuteRequest, len(g.commands))
	copy(out, g.commands)
	return out
}

type mockGitHub struct {
	sha             atomic.Value
	checkStatus     atomic.Value
	checkConclusion atomic.Value
	combined        atomic.Value
	prETag          atomic.Value
	checkETag       atomic.Value
	statusETag      atomic.Value
	mergeHits       atomic.Int32
}

func (m *mockGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/") && !strings.HasSuffix(r.URL.Path, "/merge"):
		etag, _ := m.prETag.Load().(string)
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		sha, _ := m.sha.Load().(string)
		w.Header().Set("ETag", etag)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "state": "open", "merged": false, "title": "demo",
			"head": map[string]any{"sha": sha, "ref": "feat"},
			"base": map[string]any{"ref": "main"},
		})
	case strings.HasSuffix(r.URL.Path, "/check-runs"):
		etag, _ := m.checkETag.Load().(string)
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		st, _ := m.checkStatus.Load().(string)
		conc, _ := m.checkConclusion.Load().(string)
		w.Header().Set("ETag", etag)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"check_runs":  []map[string]any{{"name": "ci", "status": st, "conclusion": conc}},
		})
	case strings.HasSuffix(r.URL.Path, "/status"):
		etag, _ := m.statusETag.Load().(string)
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		st, _ := m.combined.Load().(string)
		w.Header().Set("ETag", etag)
		_ = json.NewEncoder(w).Encode(map[string]any{"state": st, "total_count": 1, "sha": "abc"})
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
		m.mergeHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		sha, _ := m.sha.Load().(string)
		if payload["sha"] != sha {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": sha, "message": "ok"})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/releases"):
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "tag_name": "v1", "html_url": "https://example.test/r"})
	default:
		http.NotFound(w, r)
	}
}

func startMock(t *testing.T) (*mockGitHub, *httptest.Server) {
	t.Helper()
	m := &mockGitHub{}
	m.sha.Store("sha-approved")
	m.checkStatus.Store("in_progress")
	m.checkConclusion.Store("")
	m.combined.Store("pending")
	m.prETag.Store(`"pr-1"`)
	m.checkETag.Store(`"chk-1"`)
	m.statusETag.Store(`"st-1"`)
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv
}

func secretMarker() map[string]any {
	return plugin.SecretRef{Namespace: "op", Key: "gh_token"}.ToMarker()
}

func newBinding(t *testing.T, api string, dbPath string) *githubflowbinding.Binding {
	t.Helper()
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath:       dbPath,
		APIBaseURL:   api,
		PollInterval: 0,
		EmitPipeline: "githubflow.emit",
	}, nil)
	if err := b.Open(); err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func execStep(t *testing.T, b *githubflowbinding.Binding, stepType string, cfg map[string]any) (map[string]any, error) {
	t.Helper()
	exec := b.Executor(stepType)
	if exec == nil {
		t.Fatalf("missing executor %s", stepType)
	}
	return exec.Execute(context.Background(), gate.StepSpec{Type: stepType, Config: cfg}, &plugin.StepState{
		Secrets: stubResolver{values: map[string]string{"op.gh_token": leakToken}},
	})
}

func TestQueryStepsReturnPRAndCIWithoutToken(t *testing.T) {
	_, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))

	pr, err := execStep(t, b, "githubflow.pr", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7,
	})
	if err != nil {
		t.Fatalf("pr: %v", err)
	}
	if pr["head_sha"] != "sha-approved" {
		t.Fatalf("unexpected pr: %#v", pr)
	}

	ci, err := execStep(t, b, "githubflow.ci", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7,
	})
	if err != nil {
		t.Fatalf("ci: %v", err)
	}
	if ci["passed"] != false || ci["state"] != "pending" {
		t.Fatalf("expected pending CI, got %#v", ci)
	}

	raw, _ := json.Marshal([]any{pr, ci})
	if strings.Contains(string(raw), leakToken) {
		t.Fatalf("token leaked in query output: %s", raw)
	}
}

func TestPollStepReportsNotModified(t *testing.T) {
	_, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	cfg := map[string]any{"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7}

	first, err := execStep(t, b, "githubflow.poll", cfg)
	if err != nil {
		t.Fatalf("first poll: %v", err)
	}
	if first["not_modified"] != false {
		t.Fatalf("first poll should change, got %#v", first)
	}
	second, err := execStep(t, b, "githubflow.poll", cfg)
	if err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if second["not_modified"] != true {
		t.Fatalf("expected not_modified, got %#v", second)
	}
}

func TestMergeRejectsSHAMismatchAndAllowsMatch(t *testing.T) {
	mock, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))

	_, err := execStep(t, b, "githubflow.merge", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7, "expected_sha": "sha-old",
	})
	if err == nil || !strings.Contains(err.Error(), "sha-old") || !strings.Contains(err.Error(), "sha-approved") {
		t.Fatalf("expected SHA mismatch, got %v", err)
	}
	if mock.mergeHits.Load() != 0 {
		t.Fatal("mismatch must not merge")
	}

	out, err := execStep(t, b, "githubflow.merge", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7, "expected_sha": "sha-approved",
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if out["merged"] != true {
		t.Fatalf("expected merged, got %#v", out)
	}
}

func TestApprovalParamsLockSHA(t *testing.T) {
	_, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	out, err := execStep(t, b, "githubflow.approval_params", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7,
		"action": "merge", "environment": "production",
	})
	if err != nil {
		t.Fatalf("approval_params: %v", err)
	}
	if out["head_sha"] != "sha-approved" || out["repo"] != "acme/app" || out["environment"] != "production" {
		t.Fatalf("unexpected lock: %#v", out)
	}
	fields, _ := out["fields"].(map[string]any)
	if fields["head_sha"] != "sha-approved" || fields["pr_number"] != "7" {
		t.Fatalf("unexpected fields: %#v", fields)
	}
}

func TestWatchPollEmitsEventOnCIPassAndHidesToken(t *testing.T) {
	mock, srv := startMock(t)
	dbPath := filepath.Join(t.TempDir(), "githubflow.db")
	b := newBinding(t, srv.URL, dbPath)
	gateFake := &fakeGate{}
	b.SetHostGate(gateFake)

	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	watch, err := execStep(t, b, "githubflow.watch", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7,
	})
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	if watch["match_key"] != "acme/app#7" {
		t.Fatalf("unexpected watch: %#v", watch)
	}

	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll pending: %v", err)
	}
	if len(gateFake.snapshot()) != 0 {
		t.Fatalf("pending CI must not emit, got %#v", gateFake.snapshot())
	}

	mock.checkStatus.Store("completed")
	mock.checkConclusion.Store("success")
	mock.combined.Store("success")
	mock.checkETag.Store(`"chk-2"`)
	mock.statusETag.Store(`"st-2"`)

	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll success: %v", err)
	}
	cmds := gateFake.snapshot()
	if len(cmds) != 1 {
		t.Fatalf("expected one emit command, got %#v", cmds)
	}
	if cmds[0].PipelineName != "githubflow.emit" {
		t.Fatalf("unexpected pipeline: %s", cmds[0].PipelineName)
	}
	if cmds[0].Inputs["event"] != "githubflow.ci_passed" || cmds[0].Inputs["match_key"] != "acme/app#7" {
		t.Fatalf("unexpected emit inputs: %#v", cmds[0].Inputs)
	}

	rawWatch, _ := json.Marshal(watch)
	rawCmds, _ := json.Marshal(cmds)
	if strings.Contains(string(rawWatch), leakToken) || strings.Contains(string(rawCmds), leakToken) {
		t.Fatal("token leaked in watch/event payloads")
	}
	if strings.Contains(logBuf.String(), leakToken) {
		t.Fatalf("token leaked in logs: %s", logBuf.String())
	}

	dbBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db: %v", err)
	}
	if bytes.Contains(dbBytes, []byte(leakToken)) {
		t.Fatal("token plaintext persisted in githubflow.db")
	}
}

func TestTwoWatchesOnSamePRBothWake(t *testing.T) {
	mock, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	gateFake := &fakeGate{}
	b.SetHostGate(gateFake)
	cfg := map[string]any{"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7}
	if _, err := execStep(t, b, "githubflow.watch", cfg); err != nil {
		t.Fatalf("watch1: %v", err)
	}
	if _, err := execStep(t, b, "githubflow.watch", cfg); err != nil {
		t.Fatalf("watch2: %v", err)
	}
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll pending: %v", err)
	}
	mock.checkStatus.Store("completed")
	mock.checkConclusion.Store("success")
	mock.combined.Store("success")
	mock.checkETag.Store(`"chk-2"`)
	mock.statusETag.Store(`"st-2"`)
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll success: %v", err)
	}
	if got := len(gateFake.snapshot()); got != 2 {
		t.Fatalf("expected both watches to emit, got %d", got)
	}
}

func TestNewHeadAlreadyGreenStillEmitsCIPassed(t *testing.T) {
	mock, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	gateFake := &fakeGate{}
	b.SetHostGate(gateFake)
	if _, err := execStep(t, b, "githubflow.watch", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7,
	}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	mock.checkStatus.Store("completed")
	mock.checkConclusion.Store("success")
	mock.combined.Store("success")
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("first green poll: %v", err)
	}
	mock.sha.Store("sha-next")
	mock.prETag.Store(`"pr-2"`)
	mock.checkETag.Store(`"chk-2"`)
	mock.statusETag.Store(`"st-2"`)
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("new head poll: %v", err)
	}
	cmds := gateFake.snapshot()
	if len(cmds) != 2 {
		t.Fatalf("expected ci_passed for both heads, got %#v", cmds)
	}
	payload, _ := cmds[1].Inputs["payload"].(map[string]any)
	if payload["head_sha"] != "sha-next" {
		t.Fatalf("expected wakeup for new head, got %#v", cmds[1].Inputs)
	}
}

func TestPRWatchIgnoresCIPassWithoutSHAChange(t *testing.T) {
	mock, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	gateFake := &fakeGate{}
	b.SetHostGate(gateFake)
	if _, err := execStep(t, b, "githubflow.watch", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7, "event": "githubflow.pr_changed",
	}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("initial poll: %v", err)
	}
	mock.checkStatus.Store("completed")
	mock.checkConclusion.Store("success")
	mock.combined.Store("success")
	mock.checkETag.Store(`"chk-2"`)
	mock.statusETag.Store(`"st-2"`)
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("ci poll: %v", err)
	}
	if len(gateFake.snapshot()) != 0 {
		t.Fatalf("PR watch must not wake on CI-only change, got %#v", gateFake.snapshot())
	}
}

func TestEmitFailureRetriesWithoutAdvancingSnapshot(t *testing.T) {
	mock, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	gateFake := &fakeGate{failNext: true}
	b.SetHostGate(gateFake)
	if _, err := execStep(t, b, "githubflow.watch", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7,
	}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	mock.checkStatus.Store("completed")
	mock.checkConclusion.Store("success")
	mock.combined.Store("success")
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("pollOnce should swallow per-watch errors, got %v", err)
	}
	if len(gateFake.snapshot()) != 0 {
		t.Fatal("failed emit must not count as delivered")
	}
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("retry poll: %v", err)
	}
	if len(gateFake.snapshot()) != 1 {
		t.Fatalf("expected retry emit, got %#v", gateFake.snapshot())
	}
}

func TestRestartRestoresPrefixedEnvSecret(t *testing.T) {
	_, srv := startMock(t)
	dbPath := filepath.Join(t.TempDir(), "githubflow.db")
	t.Setenv("BOTGATE_GH_TOKEN", leakToken)
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: dbPath, APIBaseURL: srv.URL, PollInterval: 0, EmitPipeline: "githubflow.emit", EnvPrefix: "BOTGATE_",
	}, nil)
	if err := b.Open(); err != nil {
		t.Fatalf("open: %v", err)
	}
	exec := b.Executor("githubflow.watch")
	_, err := exec.Execute(context.Background(), gate.StepSpec{Type: "githubflow.watch", Config: map[string]any{
		"token": plugin.SecretRef{Namespace: "env", Key: "GH_TOKEN"}.ToMarker(),
		"owner": "acme", "repo": "app", "number": 7,
	}}, &plugin.StepState{Secrets: stubResolver{values: map[string]string{"env.GH_TOKEN": leakToken}}})
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	_ = b.Close()

	restarted := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: dbPath, APIBaseURL: srv.URL, PollInterval: 0, EmitPipeline: "githubflow.emit", EnvPrefix: "BOTGATE_",
	}, nil)
	if err := restarted.Open(); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	gateFake := &fakeGate{}
	restarted.SetHostGate(gateFake)
	if err := restarted.PollOnce(context.Background()); err != nil {
		t.Fatalf("restart poll: %v", err)
	}
	var ciState string
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("reopen sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT last_ci_state FROM watches LIMIT 1`).Scan(&ciState); err != nil {
		t.Fatalf("read watch snapshot: %v", err)
	}
	if ciState != "pending" {
		t.Fatalf("restart poll did not restore env token and record CI snapshot, got %q", ciState)
	}
}

func TestCustomWatchEventEmitsOnCIPass(t *testing.T) {
	mock, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	gateFake := &fakeGate{}
	b.SetHostGate(gateFake)
	if _, err := execStep(t, b, "githubflow.watch", map[string]any{
		"token": secretMarker(), "owner": "acme", "repo": "app", "number": 7, "event": "githubflow.ready",
	}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("pending poll: %v", err)
	}
	mock.checkStatus.Store("completed")
	mock.checkConclusion.Store("success")
	mock.combined.Store("success")
	mock.checkETag.Store(`"chk-2"`)
	mock.statusETag.Store(`"st-2"`)
	if err := b.PollOnce(context.Background()); err != nil {
		t.Fatalf("success poll: %v", err)
	}
	cmds := gateFake.snapshot()
	if len(cmds) != 1 || cmds[0].Inputs["event"] != "githubflow.ready" {
		t.Fatalf("expected custom event wakeup, got %#v", cmds)
	}
}

func TestEnvPrefixDoesNotFallBackToUnprefixedToken(t *testing.T) {
	_, srv := startMock(t)
	dbPath := filepath.Join(t.TempDir(), "githubflow.db")
	t.Setenv("GH_TOKEN", "ghp_wrong_unprefixed_token")
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: dbPath, APIBaseURL: srv.URL, PollInterval: 0, EmitPipeline: "githubflow.emit", EnvPrefix: "BOTGATE_",
	}, nil)
	if err := b.Open(); err != nil {
		t.Fatalf("open: %v", err)
	}
	_, err := b.Executor("githubflow.watch").Execute(context.Background(), gate.StepSpec{Type: "githubflow.watch", Config: map[string]any{
		"token": plugin.SecretRef{Namespace: "env", Key: "GH_TOKEN"}.ToMarker(),
		"owner": "acme", "repo": "app", "number": 7,
	}}, &plugin.StepState{Secrets: stubResolver{values: map[string]string{"env.GH_TOKEN": leakToken}}})
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	_ = b.Close()

	restarted := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: dbPath, APIBaseURL: srv.URL, PollInterval: 0, EmitPipeline: "githubflow.emit", EnvPrefix: "BOTGATE_",
	}, nil)
	if err := restarted.Open(); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	restarted.SetHostGate(&fakeGate{})
	if err := restarted.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}
	var ciState string
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT last_ci_state FROM watches LIMIT 1`).Scan(&ciState); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if ciState != "" {
		t.Fatalf("unprefixed fallback must not authenticate poller, snapshot=%q", ciState)
	}
}

func TestStepCapabilities(t *testing.T) {
	_, srv := startMock(t)
	b := newBinding(t, srv.URL, filepath.Join(t.TempDir(), "githubflow.db"))
	for _, name := range []string{"githubflow.pr", "githubflow.ci", "githubflow.poll", "githubflow.approval_params"} {
		caps := plugin.CapabilitiesOf(b.Executor(name))
		if !caps.ReadOnly {
			t.Fatalf("%s should be read-only", name)
		}
	}
	for _, name := range []string{"githubflow.merge", "githubflow.release", "githubflow.watch"} {
		caps := plugin.CapabilitiesOf(b.Executor(name))
		if caps.ReadOnly {
			t.Fatalf("%s should be mutating", name)
		}
	}
}
