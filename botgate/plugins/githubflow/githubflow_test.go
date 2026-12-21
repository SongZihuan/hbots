package githubflowbinding_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	ghsvc "github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
	githubflowbinding "github.com/SongZihuan/hbots/botgate/plugins/githubflow"
)

const (
	testSecret = "whsec_githubflow_plugin_unit_test"
	testToken  = "ghp_plugin_unit_test_token_do_not_leak"
	testSHA    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherSHA   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type fakeSecrets map[string]string

func (f fakeSecrets) Get(_ context.Context, ns, key string) (string, error) {
	if v, ok := f[ns+"."+key]; ok {
		return v, nil
	}
	if v, ok := f[key]; ok {
		return v, nil
	}
	return "", errors.New("missing secret")
}

type captureReg struct {
	steps map[string]plugin.StepExecutor
	bg    []func(context.Context, plugin.Host) error
}

func (r *captureReg) Host() plugin.Host { return nil }
func (r *captureReg) RegisterStep(exec plugin.StepExecutor) {
	r.steps[exec.Type()] = exec
}
func (r *captureReg) RegisterVarProvider(string, plugin.ValueProvider)    {}
func (r *captureReg) RegisterSecretProvider(string, plugin.ValueProvider) {}
func (r *captureReg) AddBackground(_ string, fn func(context.Context, plugin.Host) error) {
	r.bg = append(r.bg, fn)
}

type mockGitHub struct {
	prSHA           atomic.Value
	prState         atomic.Value
	mergeState      atomic.Value
	prDraft         atomic.Bool
	checkStatus     atomic.Value
	checkConclusion atomic.Value
	combined        atomic.Value
	lastCheckSHA    atomic.Value
	mergeHits       atomic.Int32
	releaseHits     atomic.Int32
	lastAuth        atomic.Value
	lastOwner       atomic.Value
	lastRepo        atomic.Value
}

func (m *mockGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		m.lastAuth.Store(r.Header.Get("Authorization"))
		m.lastOwner.Store(r.PathValue("owner"))
		m.lastRepo.Store(r.PathValue("repo"))
		sha, _ := m.prSHA.Load().(string)
		state, mergeState := "open", "clean"
		if v, _ := m.prState.Load().(string); v != "" {
			state = v
		}
		if v, _ := m.mergeState.Load().(string); v != "" {
			mergeState = v
		}
		var mergeable any = mergeState != "dirty"
		if mergeState == "unknown" {
			mergeable = nil
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 12, "state": state, "draft": m.prDraft.Load(), "merged": state != "open", "title": "ship it",
			"html_url": "https://github.com/acme/app/pull/12", "changed_files": 3, "additions": 10, "deletions": 2,
			"mergeable": mergeable, "mergeable_state": mergeState,
			"head": map[string]any{"sha": sha, "ref": "feat"},
			"base": map[string]any{"ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		m.lastCheckSHA.Store(r.PathValue("sha"))
		status, conclusion := "completed", "success"
		if v, _ := m.checkStatus.Load().(string); v != "" {
			status = v
		}
		if v, _ := m.checkConclusion.Load().(string); v != "" {
			conclusion = v
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"check_runs":  []map[string]any{{"name": "ci", "status": status, "conclusion": conclusion, "html_url": "https://github.com/acme/app/runs/1"}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		combined := "success"
		if v, _ := m.combined.Load().(string); v != "" {
			combined = v
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": combined, "sha": r.PathValue("sha"), "total_count": 1, "statuses": []map[string]any{{"context": "legacy", "state": combined, "target_url": "https://ci.example/legacy"}}})
	})
	mux.HandleFunc("PUT /repos/{owner}/{repo}/pulls/{number}/merge", func(w http.ResponseWriter, r *http.Request) {
		m.mergeHits.Add(1)
		m.lastAuth.Store(r.Header.Get("Authorization"))
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": body["sha"], "message": "ok"})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/releases/tags/{tag}", func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/tags/{tag}", func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})
	mux.HandleFunc("POST /repos/{owner}/{repo}/releases", func(w http.ResponseWriter, r *http.Request) {
		m.releaseHits.Add(1)
		m.lastAuth.Store(r.Header.Get("Authorization"))
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 1, "tag_name": body["tag_name"], "name": body["name"],
			"target_commitish": body["target_commitish"], "html_url": "https://github.com/acme/app/releases/1",
		})
	})
	return mux
}

func secretRef(key string) map[string]any {
	return plugin.SecretRef{Key: key}.ToMarker()
}

func testState() *plugin.StepState {
	return &plugin.StepState{Secrets: fakeSecrets{"webhook": testSecret, "gh": testToken}}
}

func mount(t *testing.T, apiURL string) (*githubflowbinding.Binding, *captureReg) {
	t.Helper()
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: filepath.Join(t.TempDir(), "githubflow.db"), APIBaseURL: apiURL,
	}, nil)
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, fn := range reg.bg {
			_ = fn(ctx, nil)
		}
	})
	return b, reg
}

func execStep(t *testing.T, reg *captureReg, stepType string, cfg map[string]any) (map[string]any, error) {
	t.Helper()
	exec := reg.steps[stepType]
	if exec == nil {
		t.Fatalf("missing step %s", stepType)
	}
	return exec.Execute(context.Background(), gate.StepSpec{Type: stepType, Config: cfg}, testState())
}

func TestConfigValidateAndDefaults(t *testing.T) {
	cfg := githubflowbinding.DefaultConfig()
	if cfg.DBPath != "./data/githubflow.db" {
		t.Fatalf("unexpected default db path: %q", cfg.DBPath)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config: %v", err)
	}
	if err := (githubflowbinding.Config{}).Validate(); err == nil {
		t.Fatal("expected empty db_path to fail")
	}
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{}, nil)
	if b.Name() != "githubflow" {
		t.Fatalf("unexpected name %q", b.Name())
	}
}

func TestRegisterStepsAndCapabilities(t *testing.T) {
	_, reg := mount(t, "")
	want := []string{"githubflow.accept", "githubflow.lock", "githubflow.approve", "githubflow.reject", "githubflow.get", "githubflow.pr", "githubflow.ci", "githubflow.snapshot", "githubflow.checks", "githubflow.verify_ready", "githubflow.execute", "githubflow.release", "githubflow.settle"}
	if len(reg.steps) != len(want) {
		t.Fatalf("registered %d steps, want %d", len(reg.steps), len(want))
	}
	for _, name := range want {
		exec := reg.steps[name]
		if exec == nil {
			t.Fatalf("missing %s", name)
		}
		caps := plugin.CapabilitiesOf(exec)
		readOnly := name == "githubflow.get" || name == "githubflow.pr" || name == "githubflow.ci" || name == "githubflow.snapshot" || name == "githubflow.checks" || name == "githubflow.verify_ready"
		if caps.ReadOnly != readOnly || caps.Modes != plugin.StepBoth {
			t.Fatalf("%s capabilities: %+v", name, caps)
		}
		if !caps.Allows(gate.KindCommand, gate.ModeAsync) {
			t.Fatalf("%s should allow command/async", name)
		}
		if caps.Allows(gate.KindQuery, gate.ModeSync) != readOnly {
			t.Fatalf("%s query allowance mismatch", name)
		}
	}
}

func TestAcceptWebhookPersistsAndDedups(t *testing.T) {
	_, reg := mount(t, "")
	payload := `{"action":"opened","number":12,"pull_request":{"number":12,"head":{"sha":"` + testSHA + `"}},"repository":{"name":"app","owner":{"login":"acme"}}}`
	cfg := map[string]any{
		"secret": secretRef("webhook"), "payload": payload,
		"signature": ghsvc.SignPayload(testSecret, []byte(payload)),
		"event":     ghsvc.EventPullRequest, "delivery_id": "deliv-1",
	}
	out, err := execStep(t, reg, "githubflow.accept", cfg)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if out["duplicate"] != false || out["pr_number"] != 12 || out["head_sha"] != testSHA || out["full_name"] != "acme/app" {
		t.Fatalf("unexpected accept output: %#v", out)
	}
	again, err := execStep(t, reg, "githubflow.accept", cfg)
	if err != nil {
		t.Fatalf("duplicate accept: %v", err)
	}
	if again["duplicate"] != true {
		t.Fatalf("expected duplicate delivery, got %#v", again)
	}
	if _, err := execStep(t, reg, "githubflow.accept", map[string]any{
		"secret": secretRef("webhook"), "payload": payload, "signature": "sha256=00",
		"event": ghsvc.EventPullRequest, "delivery_id": "deliv-bad",
	}); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("expected unauthorized webhook, got %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.accept", map[string]any{
		"secret": testSecret, "payload": payload, "signature": ghsvc.SignPayload(testSecret, []byte(payload)),
		"event": ghsvc.EventPullRequest, "delivery_id": "deliv-plain",
	}); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("plaintext webhook secret must be rejected, got %v", err)
	}

	ping := []byte(`{"zen":"Keep it logically awesome."}`)
	pingOut, err := execStep(t, reg, "githubflow.accept", map[string]any{
		"secret": secretRef("webhook"), "payload": ping,
		"signature": ghsvc.SignPayload(testSecret, ping),
		"event":     ghsvc.EventPing, "delivery_id": "deliv-ping",
	})
	if err != nil || pingOut["event"] != ghsvc.EventPing || pingOut["duplicate"] != false {
		t.Fatalf("ping accept: %#v %v", pingOut, err)
	}
}

func TestLockApproveRejectAndGet(t *testing.T) {
	_, reg := mount(t, "")
	locked, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-1", "action": "merge", "repo": "acme/app",
		"pr_number": 12, "head_sha": testSHA, "environment": "prod",
	})
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	if locked["status"] != "pending" || locked["head_sha"] != testSHA {
		t.Fatalf("unexpected lock: %#v", locked)
	}
	dup, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-other", "action": "merge", "owner": "acme", "name": "app",
		"pr_number": float64(12), "head_sha": testSHA, "environment": "prod",
	})
	if err != nil {
		t.Fatalf("dedup lock: %v", err)
	}
	if dup["flow_id"] != "flow-1" {
		t.Fatalf("dedup should return original flow, got %#v", dup)
	}
	got, err := execStep(t, reg, "githubflow.get", map[string]any{"flow_id": "flow-1"})
	if err != nil || got["status"] != "pending" {
		t.Fatalf("get: %#v %v", got, err)
	}
	approved, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-1", "reason": "human ok"})
	if err != nil || approved["status"] != "approved" {
		t.Fatalf("approve: %#v %v", approved, err)
	}
	if _, err := execStep(t, reg, "githubflow.reject", map[string]any{"flow_id": "flow-1"}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("reject after approve should fail, got %v", err)
	}

	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-rel", "action": "release", "repo": "acme/app",
		"head_sha": testSHA, "release_tag": "v1.0.0",
	}); err != nil {
		t.Fatalf("release lock: %v", err)
	}
	rejected, err := execStep(t, reg, "githubflow.reject", map[string]any{"flow_id": "flow-rel", "reason": "no"})
	if err != nil || rejected["status"] != "rejected" {
		t.Fatalf("reject: %#v %v", rejected, err)
	}
	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{"action": "merge", "repo": "acme/app"}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("incomplete lock should fail, got %v", err)
	}
	locked64, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-i64", "action": "merge", "repo": "acme/app",
		"pr_number": int64(12), "head_sha": testSHA,
	})
	if err != nil || locked64["pr_number"] != 12 {
		t.Fatalf("int64 pr_number lock: %#v %v", locked64, err)
	}
}

func TestQueryPRAndCIWithoutLeakingToken(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	_, reg := mount(t, srv.URL)

	pr, err := execStep(t, reg, "githubflow.pr", map[string]any{
		"repo": "acme/app", "pr_number": 12, "token": secretRef("gh"),
	})
	if err != nil {
		t.Fatalf("pr: %v", err)
	}
	if pr["head_sha"] != testSHA || pr["title"] != "ship it" {
		t.Fatalf("unexpected pr: %#v", pr)
	}
	if pr["owner"] != "acme" || pr["repo"] != "app" || pr["changed_files"] != 3 || pr["mergeable_state"] != "clean" {
		t.Fatalf("pr snapshot fields missing: %#v", pr)
	}
	ci, err := execStep(t, reg, "githubflow.ci", map[string]any{
		"owner": "acme", "repo": "app", "pr_number": 12, "token": secretRef("gh"),
	})
	if err != nil {
		t.Fatalf("ci: %v", err)
	}
	if ci["passed"] != true || ci["state"] != ghsvc.CISuccess {
		t.Fatalf("unexpected ci: %#v", ci)
	}
	if auth, _ := mock.lastAuth.Load().(string); auth != "Bearer "+testToken {
		t.Fatalf("expected bearer token injection, got %q", auth)
	}
	raw, _ := json.Marshal([]any{pr, ci})
	if strings.Contains(string(raw), testToken) {
		t.Fatalf("token leaked in query output: %s", raw)
	}
	if _, err := execStep(t, reg, "githubflow.pr", map[string]any{
		"repo": "acme/app", "pr_number": 12, "token": testToken,
	}); !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("plaintext github token must be rejected, got %v", err)
	}
	anon, err := execStep(t, reg, "githubflow.pr", map[string]any{"repo": "acme/app", "pr_number": 12})
	if err != nil || anon["head_sha"] != testSHA {
		t.Fatalf("0-token pr query: %#v %v", anon, err)
	}
	if auth, _ := mock.lastAuth.Load().(string); auth != "" {
		t.Fatalf("0-token query must not send Authorization, got %q", auth)
	}
	i64, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"repo": "acme/app", "pr_number": int64(12)},
	}, testState())
	if err != nil || i64["number"] != 12 {
		t.Fatalf("int64 pr_number query: %#v %v", i64, err)
	}
	kept, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "name": "app", "pr_number": 12},
	}, &plugin.StepState{Inputs: map[string]any{"repo": "evil/other", "name": "other", "owner": "evil"}, Secrets: testState().Secrets})
	if err != nil || kept["head_sha"] != testSHA {
		t.Fatalf("configured repo must ignore input aliases: %#v %v", kept, err)
	}
	if owner, _ := mock.lastOwner.Load().(string); owner != "acme" {
		t.Fatalf("configured owner overridden: %q", owner)
	}
	if repo, _ := mock.lastRepo.Load().(string); repo != "app" {
		t.Fatalf("configured repo overridden: %q", repo)
	}
	partial, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "pr_number": 12},
	}, &plugin.StepState{Inputs: map[string]any{"name": "app"}, Secrets: testState().Secrets})
	if err != nil || partial["head_sha"] != testSHA {
		t.Fatalf("partial owner config should accept input name: %#v %v", partial, err)
	}
	if owner, _ := mock.lastOwner.Load().(string); owner != "acme" {
		t.Fatalf("partial owner mismatch: %q", owner)
	}
	if repo, _ := mock.lastRepo.Load().(string); repo != "app" {
		t.Fatalf("partial name mismatch: %q", repo)
	}
	full, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"repo": "acme/app", "owner": "acme", "pr_number": 12},
	}, testState())
	if err != nil || full["head_sha"] != testSHA {
		t.Fatalf("slash repo with owner should still parse: %#v %v", full, err)
	}
	if owner, _ := mock.lastOwner.Load().(string); owner != "acme" {
		t.Fatalf("slash repo owner mismatch: %q", owner)
	}
	if repo, _ := mock.lastRepo.Load().(string); repo != "app" {
		t.Fatalf("slash repo name mismatch: %q", repo)
	}
	matched, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "pr_number": 12},
	}, &plugin.StepState{Inputs: map[string]any{"repo": "acme/app"}, Secrets: testState().Secrets})
	if err != nil || matched["head_sha"] != testSHA {
		t.Fatalf("partial owner config should accept matching input repo: %#v %v", matched, err)
	}
	if _, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "pr_number": 12},
	}, &plugin.StepState{Inputs: map[string]any{"repo": "evil/other", "name": "app"}, Secrets: testState().Secrets}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("conflicting input repo must be rejected, got %v", err)
	}
	if _, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "name": "app", "repo": "evil/other", "pr_number": 12},
	}, testState()); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("conflicting config repo must be rejected, got %v", err)
	}
	if _, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "name": "app", "repo": "https://github.com/acme/app", "pr_number": 12},
	}, testState()); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("invalid slash repo must be rejected, got %v", err)
	}
	agree, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"owner": "acme", "name": "app", "repo": "acme/app", "pr_number": 12},
	}, testState())
	if err != nil || agree["head_sha"] != testSHA {
		t.Fatalf("consistent repo and owner/name should parse: %#v %v", agree, err)
	}
	if _, err := reg.steps["githubflow.pr"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.pr", Config: map[string]any{"pr_number": 12},
	}, &plugin.StepState{Inputs: map[string]any{"owner": "acme", "name": "app", "repo": "evil/other"}, Secrets: testState().Secrets}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("conflicting input identity must be rejected, got %v", err)
	}
}

func TestSnapshotChecksAndVerifyReady(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	_, reg := mount(t, srv.URL)

	snap, err := execStep(t, reg, "githubflow.snapshot", map[string]any{
		"repo": "acme/app", "pr_number": 12, "token": secretRef("gh"),
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snap["head_sha"] != testSHA || snap["draft"] != false || snap["additions"] != 10 || snap["html_url"] == "" {
		t.Fatalf("unexpected snapshot: %#v", snap)
	}

	checks, err := execStep(t, reg, "githubflow.checks", map[string]any{
		"repo": "acme/app", "head_sha": testSHA, "token": secretRef("gh"),
	})
	if err != nil {
		t.Fatalf("checks: %v", err)
	}
	if checks["verdict"] != ghsvc.CheckPassed || checks["passed"] != true || checks["empty"] != false {
		t.Fatalf("unexpected checks: %#v", checks)
	}
	mock.prSHA.Store(otherSHA)
	locked, err := execStep(t, reg, "githubflow.checks", map[string]any{
		"repo": "acme/app", "pr_number": 12, "head_sha": testSHA, "token": secretRef("gh"),
	})
	if err != nil {
		t.Fatalf("checks with explicit sha: %v", err)
	}
	if locked["sha"] != testSHA {
		t.Fatalf("explicit head_sha must win over current PR head, got %#v", locked)
	}
	if got, _ := mock.lastCheckSHA.Load().(string); got != testSHA {
		t.Fatalf("checks queried %q, want explicit head_sha %q", got, testSHA)
	}
	mock.prSHA.Store(testSHA)

	ready, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA, "token": secretRef("gh"),
	})
	if err != nil || ready["ready"] != true || ready["reason"] != "" {
		t.Fatalf("verify_ready green: %#v %v", ready, err)
	}

	mock.prSHA.Store(otherSHA)
	stale, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "head_sha": testSHA, "token": secretRef("gh"),
	})
	if err != nil || stale["ready"] != false || stale["reason"] != ghsvc.ReasonSHAChanged {
		t.Fatalf("verify_ready sha_changed: %#v %v", stale, err)
	}

	mock.prSHA.Store(testSHA)
	mock.mergeState.Store("dirty")
	conflict, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA,
	})
	if err != nil || conflict["reason"] != ghsvc.ReasonMergeConflict {
		t.Fatalf("verify_ready merge_conflict: %#v %v", conflict, err)
	}

	mock.mergeState.Store("clean")
	mock.checkConclusion.Store("failure")
	failed, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA,
	})
	if err != nil || failed["reason"] != ghsvc.ReasonChecksFailed {
		t.Fatalf("verify_ready checks_failed: %#v %v", failed, err)
	}

	mock.checkConclusion.Store("success")
	mock.checkStatus.Store("in_progress")
	mock.combined.Store("pending")
	pending, err := execStep(t, reg, "githubflow.checks", map[string]any{
		"repo": "acme/app", "pr_number": 12,
	})
	if err != nil || pending["verdict"] != ghsvc.CheckPending {
		t.Fatalf("checks pending: %#v %v", pending, err)
	}
	wait, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA,
	})
	if err != nil || wait["reason"] != ghsvc.ReasonChecksPending {
		t.Fatalf("verify_ready checks_pending: %#v %v", wait, err)
	}

	mock.checkStatus.Store("completed")
	mock.combined.Store("success")
	mock.prState.Store("closed")
	closed, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA,
	})
	if err != nil || closed["reason"] != ghsvc.ReasonPRNotOpen {
		t.Fatalf("verify_ready pr_not_open: %#v %v", closed, err)
	}

	mock.prState.Store("open")
	mock.prDraft.Store(true)
	mock.mergeState.Store("draft")
	draft, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA,
	})
	if err != nil || draft["reason"] != ghsvc.ReasonPRDraft {
		t.Fatalf("verify_ready pr_draft: %#v %v", draft, err)
	}

	mock.prDraft.Store(false)
	mock.mergeState.Store("unknown")
	unknown, err := execStep(t, reg, "githubflow.verify_ready", map[string]any{
		"repo": "acme/app", "pr_number": 12, "expected_head_sha": testSHA,
	})
	if err != nil || unknown["reason"] != ghsvc.ReasonMergeabilityUnknown {
		t.Fatalf("verify_ready mergeability_unknown: %#v %v", unknown, err)
	}
	raw, _ := json.Marshal([]any{snap, checks, ready, stale, conflict, failed, pending, wait, closed, draft, unknown})
	if strings.Contains(string(raw), testToken) {
		t.Fatalf("token leaked in ready output: %s", raw)
	}
}

func TestExecuteApprovedMergeAndRelease(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	_, reg := mount(t, srv.URL)

	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-merge", "action": "merge", "repo": "acme/app", "pr_number": 12, "head_sha": testSHA,
	}); err != nil {
		t.Fatalf("lock merge: %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.execute", map[string]any{
		"flow_id": "flow-merge", "token": secretRef("gh"),
	}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("pending flow must not execute, got %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-merge"}); err != nil {
		t.Fatalf("approve merge: %v", err)
	}
	merged, err := execStep(t, reg, "githubflow.execute", map[string]any{
		"flow_id": "flow-merge", "token": secretRef("gh"), "merge_method": "squash",
	})
	if err != nil {
		t.Fatalf("execute merge: %v", err)
	}
	if merged["status"] != "executed" || mock.mergeHits.Load() != 1 {
		t.Fatalf("merge result %#v hits=%d", merged, mock.mergeHits.Load())
	}
	again, err := execStep(t, reg, "githubflow.execute", map[string]any{
		"flow_id": "flow-merge", "token": secretRef("gh"),
	})
	if err != nil || again["status"] != "executed" || mock.mergeHits.Load() != 1 {
		t.Fatalf("idempotent merge: %#v %v hits=%d", again, err, mock.mergeHits.Load())
	}

	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-stale", "action": "merge", "repo": "acme/app", "pr_number": 12, "head_sha": otherSHA,
	}); err != nil {
		t.Fatalf("lock stale: %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-stale"}); err != nil {
		t.Fatalf("approve stale: %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.execute", map[string]any{
		"flow_id": "flow-stale", "token": secretRef("gh"),
	}); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("SHA mismatch should fail, got %v", err)
	}
	stale, err := execStep(t, reg, "githubflow.get", map[string]any{"flow_id": "flow-stale"})
	if err != nil || stale["status"] != "failed" {
		t.Fatalf("stale flow should be failed: %#v %v", stale, err)
	}

	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-rel", "action": "release", "repo": "acme/app", "head_sha": testSHA, "release_tag": "v1.0.0",
	}); err != nil {
		t.Fatalf("lock release: %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-rel"}); err != nil {
		t.Fatalf("approve release: %v", err)
	}
	rel, err := execStep(t, reg, "githubflow.execute", map[string]any{
		"flow_id": "flow-rel", "token": secretRef("gh"),
	})
	if err != nil || rel["status"] != "executed" || mock.releaseHits.Load() != 1 {
		t.Fatalf("release: %#v %v hits=%d", rel, err, mock.releaseHits.Load())
	}
	raw, _ := json.Marshal([]any{merged, rel})
	if strings.Contains(string(raw), testToken) {
		t.Fatalf("token leaked in execute output: %s", raw)
	}
}

func TestExecuteInputsFallbackAndMissingFlow(t *testing.T) {
	_, reg := mount(t, "")
	exec := reg.steps["githubflow.get"]
	_, err := exec.Execute(context.Background(), gate.StepSpec{Type: "githubflow.get"}, &plugin.StepState{
		Inputs: map[string]any{"flow_id": "missing"},
	})
	if !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
	if _, err := execStep(t, reg, "githubflow.get", nil); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("missing flow_id: %v", err)
	}
}

func TestClosedStoreDoesNotReopen(t *testing.T) {
	b, reg := mount(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fn := range reg.bg {
		if err := fn(ctx, nil); err != nil {
			t.Fatalf("close: %v", err)
		}
	}
	_, err := reg.steps["githubflow.get"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.get", Config: map[string]any{"flow_id": "flow-1"},
	}, testState())
	if !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("closed store must reject later steps, got %v", err)
	}
	if b == nil {
		t.Fatal("binding missing")
	}
}

func TestRequiredSecretRejectsEmptyResolution(t *testing.T) {
	_, reg := mount(t, "")
	_, err := reg.steps["githubflow.execute"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.execute", Config: map[string]any{"flow_id": "flow-1", "token": secretRef("gh")},
	}, &plugin.StepState{Secrets: fakeSecrets{"gh": ""}})
	if !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("empty resolved token must be rejected, got %v", err)
	}
	_, err = reg.steps["githubflow.execute"].Execute(context.Background(), gate.StepSpec{
		Type: "githubflow.execute", Config: map[string]any{"flow_id": "flow-1", "token": map[string]any{"not": "a-marker"}},
	}, testState())
	if !errors.Is(err, gate.ErrUnauthorized) {
		t.Fatalf("non-marker token must be rejected, got %v", err)
	}
}

type captureNotifier struct {
	mu    sync.Mutex
	calls []string
}

func (c *captureNotifier) Notify(_ context.Context, to, kind string, _ map[string]any) error {
	c.mu.Lock()
	c.calls = append(c.calls, to+"/"+kind)
	c.mu.Unlock()
	return nil
}

func TestSettleResumesOrphanSettlingFlow(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	db := filepath.Join(t.TempDir(), "githubflow.db")
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{DBPath: db, APIBaseURL: srv.URL}, srv.Client())
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, fn := range reg.bg {
			_ = fn(ctx, nil)
		}
	})
	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-settle", "action": "merge", "repo": "acme/app", "pr_number": 12, "head_sha": testSHA,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-settle"}); err != nil {
		t.Fatal(err)
	}
	st, err := ghsvc.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if ok, err := st.UpdateFlowIf(context.Background(), "flow-settle", ghsvc.StatusApproved, ghsvc.StatusSettling, "settling"); err != nil || !ok {
		t.Fatalf("mark settling: ok=%v err=%v", ok, err)
	}
	got, err := execStep(t, reg, "githubflow.settle", map[string]any{"flow_id": "flow-settle", "token": secretRef("gh")})
	if err != nil || got["status"] != "executed" || mock.mergeHits.Load() != 1 {
		t.Fatalf("resume settling: %#v err=%v hits=%d", got, err, mock.mergeHits.Load())
	}
}

func TestSettleCancelRevertsWithDetachedContext(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/pulls/") {
			once.Do(func() { close(started) })
			<-r.Context().Done()
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	db := filepath.Join(t.TempDir(), "githubflow.db")
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{DBPath: db, APIBaseURL: srv.URL}, srv.Client())
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, fn := range reg.bg {
			_ = fn(ctx, nil)
		}
	})
	st, err := ghsvc.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.PutFlow(context.Background(), &ghsvc.FlowRecord{
		ID: "flow-cancel", Status: ghsvc.StatusApproved, AutoSettle: true, Mode: ghsvc.ModeRelease, MergeMethod: "squash",
		Lock: ghsvc.ApprovalLock{Action: ghsvc.ActionMerge, Owner: "acme", Name: "app", PRNumber: 12, HeadSHA: testSHA},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := reg.steps["githubflow.settle"].Execute(ctx, gate.StepSpec{
			Type: "githubflow.settle", Config: map[string]any{"flow_id": "flow-cancel", "token": secretRef("gh")},
		}, testState())
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; err == nil {
		t.Fatal("expected cancelled settle to return error")
	}
	got, err := st.GetFlow(context.Background(), "flow-cancel")
	if err != nil || got.Status != ghsvc.StatusApproved {
		t.Fatalf("cancelled settle must revert to approved, got %+v err=%v", got, err)
	}
}

func TestSettleCancelDuringMergeRevertsAndRetries(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var hang atomic.Bool
	hang.Store(true)
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	inner := mock.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/merge") && hang.Load() {
			_, _ = io.Copy(io.Discard, r.Body)
			once.Do(func() { close(started) })
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	db := filepath.Join(t.TempDir(), "githubflow.db")
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{DBPath: db, APIBaseURL: srv.URL}, srv.Client())
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, fn := range reg.bg {
			_ = fn(ctx, nil)
		}
	})
	st, err := ghsvc.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.PutFlow(context.Background(), &ghsvc.FlowRecord{
		ID: "flow-merge-cancel", Status: ghsvc.StatusApproved, AutoSettle: true, Mode: ghsvc.ModeRelease, MergeMethod: "squash",
		Lock: ghsvc.ApprovalLock{Action: ghsvc.ActionMerge, Owner: "acme", Name: "app", PRNumber: 12, HeadSHA: testSHA},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := reg.steps["githubflow.settle"].Execute(ctx, gate.StepSpec{
			Type: "githubflow.settle", Config: map[string]any{"flow_id": "flow-merge-cancel", "token": secretRef("gh")},
		}, testState())
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("merge request did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancelled merge to return error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled merge did not return")
	}
	got, err := st.GetFlow(context.Background(), "flow-merge-cancel")
	if err != nil || got.Status != ghsvc.StatusApproved {
		t.Fatalf("cancelled merge must revert to approved, got %+v err=%v", got, err)
	}
	hang.Store(false)
	out, err := execStep(t, reg, "githubflow.settle", map[string]any{"flow_id": "flow-merge-cancel", "token": secretRef("gh")})
	if err != nil || out["status"] != "executed" || mock.mergeHits.Load() != 1 {
		t.Fatalf("retry after cancelled merge: %#v err=%v hits=%d", out, err, mock.mergeHits.Load())
	}
}

func TestSettleDeadlineDuringMergeRevertsToApproved(t *testing.T) {
	release := make(chan struct{})
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	inner := mock.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/merge") {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	db := filepath.Join(t.TempDir(), "githubflow.db")
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{DBPath: db, APIBaseURL: srv.URL}, srv.Client())
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, fn := range reg.bg {
			_ = fn(ctx, nil)
		}
	})
	st, err := ghsvc.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.PutFlow(context.Background(), &ghsvc.FlowRecord{
		ID: "flow-merge-deadline", Status: ghsvc.StatusApproved, AutoSettle: true, Mode: ghsvc.ModeRelease, MergeMethod: "squash",
		Lock: ghsvc.ApprovalLock{Action: ghsvc.ActionMerge, Owner: "acme", Name: "app", PRNumber: 12, HeadSHA: testSHA},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := reg.steps["githubflow.settle"].Execute(ctx, gate.StepSpec{
		Type: "githubflow.settle", Config: map[string]any{"flow_id": "flow-merge-deadline", "token": secretRef("gh")},
	}, testState()); err == nil {
		t.Fatal("expected deadline during merge to return error")
	}
	got, err := st.GetFlow(context.Background(), "flow-merge-deadline")
	if err != nil || got.Status != ghsvc.StatusApproved {
		t.Fatalf("deadline during merge must revert to approved, got %+v err=%v", got, err)
	}
}

func TestReleaseNotifyUsesInjectedNotifier(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: filepath.Join(t.TempDir(), "githubflow.db"), APIBaseURL: srv.URL, PollInterval: 20 * time.Millisecond, PollTimeout: time.Second,
	}, srv.Client())
	notes := &captureNotifier{}
	b.SetNotifier(notes)
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(func() {
		stop()
		for _, fn := range reg.bg {
			_ = fn(ctx, nil)
		}
	})
	for _, fn := range reg.bg {
		go func(fn func(context.Context, plugin.Host) error) { _ = fn(ctx, nil) }(fn)
	}
	if _, err := execStep(t, reg, "githubflow.release", map[string]any{
		"repo": "acme/app", "pr_number": 12, "token": secretRef("gh"), "bot_target": "bot", "approver_target": "human-approver",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		notes.mu.Lock()
		n := len(notes.calls)
		notes.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected injected notifier to receive approval ticket")
}

func TestApproveReloadErrorIsReturned(t *testing.T) {
	db := filepath.Join(t.TempDir(), "githubflow.db")
	b := githubflowbinding.NewWithConfig(githubflowbinding.Config{DBPath: db}, nil)
	reg := &captureReg{steps: map[string]plugin.StepExecutor{}}
	if err := b.Register(reg); err != nil {
		t.Fatal(err)
	}
	if _, err := execStep(t, reg, "githubflow.lock", map[string]any{
		"flow_id": "flow-approve", "action": "merge", "repo": "acme/app", "pr_number": 12, "head_sha": testSHA,
	}); err != nil {
		t.Fatal(err)
	}
	st, err := ghsvc.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-approve"}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fn := range reg.bg {
		_ = fn(ctx, nil)
	}
	if _, err := execStep(t, reg, "githubflow.approve", map[string]any{"flow_id": "flow-approve"}); err == nil {
		t.Fatal("expected closed store reload to return error")
	}
}
