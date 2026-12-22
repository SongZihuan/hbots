package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	envbinding "github.com/SongZihuan/hbots/botgate/plugins/env"
	githubflowbinding "github.com/SongZihuan/hbots/botgate/plugins/githubflow"
	notifybinding "github.com/SongZihuan/hbots/botgate/plugins/notify"
)

const (
	releaseBotToken      = "bg_release_bot_token"
	releaseApproverToken = "bg_release_approver_token"
	releaseHeadSHA       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	releaseOtherSHA      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	releaseGitHubToken   = "ghp_release_loop_token_do_not_leak"
)

type releaseGitHub struct {
	mu          sync.Mutex
	sha         string
	state       string
	draft       bool
	mergeable   bool
	mergeState  string
	checkStatus string
	conclusion  string
	mergeHits   atomic.Int32
	failNextPR  int
}

func (m *releaseGitHub) snapshot() (sha, state, mergeState, checkStatus, conclusion string, draft, mergeable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sha, m.state, m.mergeState, m.checkStatus, m.conclusion, m.draft, m.mergeable
}

func (m *releaseGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		if m.takePRFailure() {
			http.Error(w, "transient", http.StatusInternalServerError)
			return
		}
		sha, state, mergeState, _, _, draft, mergeable := m.snapshot()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 12, "state": state, "draft": draft, "merged": false, "title": "ship it",
			"html_url": "https://github.com/acme/app/pull/12", "changed_files": 3, "additions": 10, "deletions": 2,
			"mergeable": mergeable, "mergeable_state": mergeState,
			"head": map[string]any{"sha": sha, "ref": "feat"}, "base": map[string]any{"ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, _ *http.Request) {
		_, _, _, status, conclusion, _, _ := m.snapshot()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"check_runs":  []map[string]any{{"name": "ci", "status": status, "conclusion": conclusion, "html_url": "https://github.com/acme/app/runs/1"}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		_, _, _, status, conclusion, _, _ := m.snapshot()
		combined := "success"
		if status != "completed" {
			combined = "pending"
		} else if conclusion != "success" {
			combined = "failure"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": combined, "sha": r.PathValue("sha"), "total_count": 1, "statuses": []map[string]any{{"context": "legacy", "state": combined}}})
	})
	mux.HandleFunc("PUT /repos/{owner}/{repo}/pulls/{number}/merge", func(w http.ResponseWriter, r *http.Request) {
		m.mergeHits.Add(1)
		sha, _, _, _, _, _, _ := m.snapshot()
		_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": sha, "message": "ok"})
		_ = r
	})
	return mux
}

func (m *releaseGitHub) takePRFailure() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNextPR <= 0 {
		return false
	}
	m.failNextPR--
	return true
}

func bootReleaseLoop(t *testing.T, gh *releaseGitHub) (*engineGate, func()) {
	t.Helper()
	return bootReleaseLoopTimeout(t, gh, 2*time.Second)
}

func bootReleaseLoopTimeout(t *testing.T, gh *releaseGitHub, pollTimeout time.Duration) (*engineGate, func()) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeReleasePipelines(t, pipeDir)
	t.Setenv("GITHUB_TOKEN", releaseGitHubToken)

	authB := newSeededAuth(t, filepath.Join(tmp, "auth.db"))
	if err := authB.Service().SeedIdentities(ctx, []*authsvc.Identity{
		{ID: "bot", Source: "local", ExternalID: "bot", Name: "Bot", Token: releaseBotToken, Roles: []string{"bot"}},
		{ID: "human-approver", Source: "local", ExternalID: "human-approver", Name: "Approver", Token: releaseApproverToken, Roles: []string{"ops-approver"}},
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gh.handler())
	ghB := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath: filepath.Join(tmp, "githubflow.db"), APIBaseURL: srv.URL,
		PollInterval: 25 * time.Millisecond, PollTimeout: pollTimeout, ApproverTarget: "human-approver",
	}, srv.Client())
	notifyB := notifybinding.NewWithConfig(notifybinding.Config{DBPath: filepath.Join(tmp, "custom-notify.db"), Adapter: "local"})
	ghB.SetNotifier(notifyB)
	inst, cleanup := bootTestInstance(t, engine.Config{DBPath: dbPath, WorkflowsDBPath: filepath.Join(tmp, "workflows.db"), PipelinesDir: pipeDir}, authB, envbinding.New(""), ghB, notifyB)
	return &engineGate{t: t, gate: inst.Gate, tmp: tmp}, func() {
		cleanup()
		srv.Close()
	}
}

type engineGate struct {
	t    *testing.T
	gate gate.Gate
	tmp  string
}

func (g *engineGate) command(token, pipeline string, inputs map[string]any) map[string]any {
	g.t.Helper()
	out, err := g.commandErr(token, pipeline, inputs)
	if err != nil {
		g.t.Fatalf("%s: %v", pipeline, err)
	}
	return out
}

func (g *engineGate) commandErr(token, pipeline string, inputs map[string]any) (map[string]any, error) {
	g.t.Helper()
	res, err := g.gate.Command(context.Background(), gate.ExecuteRequest{PipelineName: pipeline, Inputs: inputs, Secrets: map[string]string{"token": token}})
	if err != nil {
		return nil, err
	}
	return res.Output, nil
}

func (g *engineGate) query(token, pipeline string, inputs map[string]any) map[string]any {
	g.t.Helper()
	res, err := g.gate.Query(context.Background(), gate.ExecuteRequest{PipelineName: pipeline, Inputs: inputs, Secrets: map[string]string{"token": token}})
	if err != nil {
		g.t.Fatalf("%s: %v", pipeline, err)
	}
	return res.Output
}

func (g *engineGate) pull(token string) []map[string]any {
	g.t.Helper()
	res, err := g.gate.Query(context.Background(), gate.ExecuteRequest{PipelineName: "notify.pull", Secrets: map[string]string{"token": token}})
	if err != nil {
		g.t.Fatalf("notify.pull: %v", err)
	}
	raw, _ := json.Marshal(res.Output["messages"])
	var msgs []map[string]any
	_ = json.Unmarshal(raw, &msgs)
	return msgs
}

func waitInbox(t *testing.T, g *engineGate, token, kind string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, msg := range g.pull(token) {
			if msg["kind"] == kind {
				payload, _ := msg["payload"].(map[string]any)
				return payload
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", kind)
	return nil
}

func TestReleaseLoopPendingPassedApproveSilentMerge(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "in_progress", conclusion: ""}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12, "owner": "evil", "name": "other"})
	flowID, _ := out["flow_id"].(string)
	if flowID == "" || out["status"] != "polling" {
		t.Fatalf("release receipt: %#v", out)
	}
	if len(g.pull(releaseBotToken)) != 0 || len(g.pull(releaseApproverToken)) != 0 {
		t.Fatal("pending checks must not notify anyone")
	}

	gh.mu.Lock()
	gh.checkStatus, gh.conclusion = "completed", "success"
	gh.mu.Unlock()

	ticket := waitInbox(t, g, releaseApproverToken, "pr_release_approval")
	if ticket["flow_id"] != flowID || ticket["locked_head_sha"] != releaseHeadSHA || ticket["title"] != "ship it" || ticket["html_url"] == "" {
		t.Fatalf("anti-spoof ticket: %#v", ticket)
	}
	if ticket["repo"] != "acme/app" || ticket["merge_method"] != "squash" {
		t.Fatalf("ticket repo/method: %#v", ticket)
	}
	if len(g.pull(releaseBotToken)) != 0 {
		t.Fatal("green checks must not notify bot")
	}

	settled := g.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": flowID, "reason": "lgtm"})
	if settled["status"] != "executed" {
		t.Fatalf("approve settle: %#v", settled)
	}
	if gh.mergeHits.Load() != 1 {
		t.Fatalf("expected silent merge, hits=%d", gh.mergeHits.Load())
	}
	if len(g.pull(releaseBotToken)) != 0 {
		t.Fatalf("successful merge must stay silent, bot inbox=%v", g.pull(releaseBotToken))
	}

	retry := g.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": flowID, "reason": "retry"})
	if retry["status"] != "executed" {
		t.Fatalf("executed release approve must be idempotent, got %#v", retry)
	}
	if gh.mergeHits.Load() != 1 {
		t.Fatalf("idempotent approve must not merge again, hits=%d", gh.mergeHits.Load())
	}
	assertNoPersistedSecrets(t, g.tmp)
}

func TestReleaseLoopChecksFailedNotifiesBotOnly(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "failure"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	payload := waitInbox(t, g, releaseBotToken, "pr_release_failed")
	if payload["reason"] != "checks_failed" || payload["flow_id"] != out["flow_id"] || payload["pr_number"] != float64(12) {
		t.Fatalf("bot failure payload: %#v", payload)
	}
	if payload["repo"] != "acme/app" || payload["head_sha"] != releaseHeadSHA {
		t.Fatalf("bot failure identity: %#v", payload)
	}
	if len(g.pull(releaseApproverToken)) != 0 {
		t.Fatal("failed checks must not bother approver")
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatal("failed checks must not merge")
	}
}

func TestReleaseLoopHumanRejectNotifiesBot(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	_ = waitInbox(t, g, releaseApproverToken, "pr_release_approval")
	flowID, _ := out["flow_id"].(string)
	rejected := g.command(releaseApproverToken, "githubflow.reject", map[string]any{"flow_id": flowID, "reason": "needs more tests"})
	if rejected["status"] != "rejected" {
		t.Fatalf("reject: %#v", rejected)
	}
	payload := waitInbox(t, g, releaseBotToken, "pr_release_failed")
	if payload["reason"] != "human_rejected" || payload["details"] != "needs more tests" || payload["flow_id"] != flowID {
		t.Fatalf("reject payload: %#v", payload)
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatal("reject must not merge")
	}
}

func TestReleaseLoopApproveSHAChangedOrConflictNotifiesBot(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	_ = waitInbox(t, g, releaseApproverToken, "pr_release_approval")
	flowID, _ := out["flow_id"].(string)

	gh.mu.Lock()
	gh.sha = releaseOtherSHA
	gh.mu.Unlock()

	settled := g.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": flowID})
	if settled["status"] != "failed" || settled["reason"] != "sha_changed" {
		t.Fatalf("sha change settle: %#v", settled)
	}
	payload := waitInbox(t, g, releaseBotToken, "pr_release_failed")
	if payload["reason"] != "sha_changed" || payload["flow_id"] != flowID {
		t.Fatalf("sha_changed notify: %#v", payload)
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatal("sha change must not merge")
	}

	gh2 := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g2, cleanup2 := bootReleaseLoop(t, gh2)
	defer cleanup2()
	out2 := g2.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	_ = waitInbox(t, g2, releaseApproverToken, "pr_release_approval")
	gh2.mu.Lock()
	gh2.mergeable, gh2.mergeState = false, "dirty"
	gh2.mu.Unlock()
	settled2 := g2.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": out2["flow_id"].(string)})
	if settled2["status"] != "failed" || settled2["reason"] != "merge_conflict" {
		t.Fatalf("conflict settle: %#v", settled2)
	}
	payload2 := waitInbox(t, g2, releaseBotToken, "pr_release_failed")
	if payload2["reason"] != "merge_conflict" {
		t.Fatalf("conflict notify: %#v", payload2)
	}
	if gh2.mergeHits.Load() != 0 {
		t.Fatal("conflict must not merge")
	}
}

func TestClassicLockApproveRejectAndExecuteStayCompatible(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	locked := g.command(releaseBotToken, "githubflow.lock", map[string]any{"action": "merge", "pr_number": 12, "head_sha": releaseHeadSHA, "flow_id": "classic-1"})
	if locked["status"] != "pending" || locked["auto_settle"] == true {
		t.Fatalf("classic lock: %#v", locked)
	}
	approved := g.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": "classic-1", "reason": "lgtm"})
	if approved["status"] != "approved" {
		t.Fatalf("classic approve must stop at approved, got %#v", approved)
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatal("classic approve must not auto merge")
	}
	executed := g.command(releaseApproverToken, "githubflow.execute", map[string]any{"flow_id": "classic-1", "merge_method": "squash"})
	if executed["status"] != "executed" || gh.mergeHits.Load() != 1 {
		t.Fatalf("classic execute: %#v hits=%d", executed, gh.mergeHits.Load())
	}

	_ = g.command(releaseBotToken, "githubflow.lock", map[string]any{"action": "merge", "pr_number": 12, "head_sha": releaseOtherSHA, "flow_id": "classic-2"})
	rejected := g.command(releaseApproverToken, "githubflow.reject", map[string]any{"flow_id": "classic-2", "reason": "nope"})
	if rejected["status"] != "rejected" {
		t.Fatalf("classic reject: %#v", rejected)
	}
}

func TestConcurrentReleaseApproveSettlesOnce(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	_ = waitInbox(t, g, releaseApproverToken, "pr_release_approval")
	flowID, _ := out["flow_id"].(string)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := g.gate.Command(context.Background(), gate.ExecuteRequest{
				PipelineName: "githubflow.approve",
				Inputs:       map[string]any{"flow_id": flowID, "reason": "lgtm"},
				Secrets:      map[string]string{"token": releaseApproverToken},
			})
			if err != nil {
				errs <- err
				return
			}
			if res.Output["status"] != "executed" {
				errs <- fmt.Errorf("status=%v", res.Output["status"])
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent approve: %v", err)
		}
	}
	if gh.mergeHits.Load() != 1 {
		t.Fatalf("concurrent approve merged %d times", gh.mergeHits.Load())
	}
	if len(g.pull(releaseBotToken)) != 0 {
		t.Fatalf("successful concurrent merge must stay silent, bot inbox=%v", g.pull(releaseBotToken))
	}
}

func TestReleaseExecuteRefusesApprovedReleaseTicket(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	flowID, _ := out["flow_id"].(string)
	_ = waitInbox(t, g, releaseApproverToken, "pr_release_approval")

	gh.mu.Lock()
	gh.failNextPR = 1
	gh.mu.Unlock()
	if _, err := g.commandErr(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": flowID, "reason": "lgtm"}); err == nil {
		t.Fatal("transient VerifyReady failure must abort settle")
	}
	got := g.query(releaseBotToken, "githubflow.get", map[string]any{"flow_id": flowID})
	if got["status"] != "approved" {
		t.Fatalf("settle must roll back to approved, got %#v", got)
	}

	if _, err := g.commandErr(releaseBotToken, "githubflow.execute", map[string]any{"flow_id": flowID, "merge_method": "squash"}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("bot execute: %v", err)
	}
	if _, err := g.commandErr(releaseApproverToken, "githubflow.execute", map[string]any{"flow_id": flowID, "merge_method": "squash"}); !errors.Is(err, gate.ErrForbidden) {
		t.Fatalf("approver execute: %v", err)
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatalf("direct execute must not merge, hits=%d", gh.mergeHits.Load())
	}
	still := g.query(releaseBotToken, "githubflow.get", map[string]any{"flow_id": flowID})
	if still["status"] != "approved" {
		t.Fatalf("refused execute must leave the ticket approved, got %#v", still)
	}

	settled := g.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": flowID, "reason": "lgtm"})
	if settled["status"] != "executed" || gh.mergeHits.Load() != 1 {
		t.Fatalf("settle after refused execute: %#v hits=%d", settled, gh.mergeHits.Load())
	}
}

func TestReleaseLoopPollTimeoutNotifiesBotOnly(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "in_progress", conclusion: ""}
	g, cleanup := bootReleaseLoopTimeout(t, gh, 150*time.Millisecond)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	flowID, _ := out["flow_id"].(string)
	payload := waitInbox(t, g, releaseBotToken, "pr_release_failed")
	if payload["reason"] != "poll_timeout" || payload["flow_id"] != flowID || payload["pr_number"] != float64(12) {
		t.Fatalf("poll timeout payload: %#v", payload)
	}
	if len(g.pull(releaseApproverToken)) != 0 {
		t.Fatal("poll timeout must not bother approver")
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatal("poll timeout must not merge")
	}
	got := g.query(releaseBotToken, "githubflow.get", map[string]any{"flow_id": flowID})
	if got["status"] != "failed" || got["reason"] != "poll_timeout" {
		t.Fatalf("poll timeout flow: %#v", got)
	}
}

func TestReleaseLoopApproveChecksTurnRedNotifiesBot(t *testing.T) {
	gh := &releaseGitHub{sha: releaseHeadSHA, state: "open", mergeable: true, mergeState: "clean", checkStatus: "completed", conclusion: "success"}
	g, cleanup := bootReleaseLoop(t, gh)
	defer cleanup()

	out := g.command(releaseBotToken, "github.release", map[string]any{"pr_number": 12})
	flowID, _ := out["flow_id"].(string)
	_ = waitInbox(t, g, releaseApproverToken, "pr_release_approval")

	gh.mu.Lock()
	gh.checkStatus, gh.conclusion = "completed", "failure"
	gh.mu.Unlock()

	settled := g.command(releaseApproverToken, "githubflow.approve", map[string]any{"flow_id": flowID, "reason": "lgtm"})
	if settled["status"] != "failed" || settled["reason"] != "checks_failed" {
		t.Fatalf("red checks at approve: %#v", settled)
	}
	payload := waitInbox(t, g, releaseBotToken, "pr_release_failed")
	if payload["reason"] != "checks_failed" || payload["flow_id"] != flowID {
		t.Fatalf("checks_failed notify: %#v", payload)
	}
	for _, msg := range g.pull(releaseApproverToken) {
		if msg["kind"] == "pr_release_failed" {
			t.Fatalf("checks_failed must not bother approver: %#v", msg)
		}
	}
	if gh.mergeHits.Load() != 0 {
		t.Fatal("red checks at approve must not merge")
	}
}

func assertNoPersistedSecrets(t *testing.T, tmp string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(tmp, "githubflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{releaseBotToken, releaseApproverToken, releaseGitHubToken, "runner_token"} {
		if strings.Contains(text, secret) {
			t.Fatalf("githubflow.db persisted secret %q", secret)
		}
	}
}

func writeReleasePipelines(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"github.release.star": `pipeline(name = "github.release", kind = "command", mode = "sync", inputs = {"pr_number": "int", "merge_method": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("pr_number", 0) > 0, "missing pr_number")
    ctx.assert(inputs.get("merge_method", "squash") in ["merge", "squash", "rebase"], "invalid merge_method")
    return True
def run(ctx, inputs, env):
    return env.githubflow.release(owner = "acme", name = "app", pr_number = inputs["pr_number"], merge_method = inputs.get("merge_method", "squash"), token = ctx.secret("env", "GITHUB_TOKEN"), bot_target = ctx.var("runner", "actor_id"), approver_target = "human-approver")
`,
		"githubflow.approve.star": `pipeline(name = "githubflow.approve", kind = "command", mode = "sync", inputs = {"flow_id": "string", "reason": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:ops-approver", "role:admin"])
    ctx.assert(inputs.get("flow_id") != "", "missing flow_id")
    return True
def run(ctx, inputs, env):
    rec = env.githubflow.approve(flow_id = inputs["flow_id"], reason = inputs.get("reason", ""))
    if rec.get("auto_settle") == True or rec.get("mode") == "release":
        return env.githubflow.settle(flow_id = inputs["flow_id"], token = ctx.secret("env", "GITHUB_TOKEN"))
    return rec
`,
		"githubflow.reject.star": `pipeline(name = "githubflow.reject", kind = "command", mode = "sync", inputs = {"flow_id": "string", "reason": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:ops-approver", "role:admin"])
    ctx.assert(inputs.get("flow_id") != "", "missing flow_id")
    return True
def run(ctx, inputs, env):
    rec = env.githubflow.reject(flow_id = inputs["flow_id"], reason = inputs.get("reason", ""))
    to = rec.get("bot_target", "")
    if to == "":
        to = rec.get("requester", "")
    if to != "":
        env.notify.send(to = to, kind = "pr_release_failed", payload = {"flow_id": rec["flow_id"], "repo": rec["owner"] + "/" + rec["repo"], "pr_number": rec["pr_number"], "head_sha": rec["head_sha"], "reason": "human_rejected", "details": inputs.get("reason", "")})
    return rec
`,
		"githubflow.lock.star": `pipeline(name = "githubflow.lock", kind = "command", mode = "sync", inputs = {"action": "string", "pr_number": "int", "head_sha": "string", "flow_id": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.githubflow.lock(owner = "acme", name = "app", action = inputs["action"], pr_number = inputs.get("pr_number", 0), head_sha = inputs["head_sha"], flow_id = inputs.get("flow_id", ""))
`,
		"githubflow.execute.star": `pipeline(name = "githubflow.execute", kind = "command", mode = "sync", inputs = {"flow_id": "string", "merge_method": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:ops-approver", "role:admin"])
    return True
def run(ctx, inputs, env):
    return env.githubflow.execute(flow_id = inputs["flow_id"], token = ctx.secret("env", "GITHUB_TOKEN"), merge_method = inputs.get("merge_method", "squash"))
`,
		"githubflow.get.star": `pipeline(name = "githubflow.get", kind = "query", mode = "sync", inputs = {"flow_id": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.githubflow.get(flow_id = inputs["flow_id"])
`,
		"notify.send.star": `pipeline(name = "notify.send", kind = "command", mode = "sync", inputs = {"to": "string", "kind": "string", "payload": "dict"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("to") != "", "missing recipient")
    return True
def run(ctx, inputs, env):
    return env.notify.send(to = inputs["to"], kind = inputs.get("kind", "approval"), payload = inputs.get("payload", {}))
`,
		"notify.pull.star": `pipeline(name = "notify.pull", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.notify.pull(after = inputs.get("after", ""), limit = inputs.get("limit", 50))
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
