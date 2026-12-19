package githubflowbinding_test

import (
	"bytes"
	"context"
	"encoding/json"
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
}

func (g *fakeGate) Command(_ context.Context, req gate.ExecuteRequest) (*gate.ExecuteResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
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
