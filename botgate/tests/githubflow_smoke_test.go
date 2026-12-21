package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	ghsvc "github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
	envbinding "github.com/SongZihuan/hbots/botgate/plugins/env"
	githubflowbinding "github.com/SongZihuan/hbots/botgate/plugins/githubflow"
)

const (
	smokeGitHubToken   = "ghp_githubflow_smoke_token_do_not_leak"
	smokeWebhookSecret = "whsec_githubflow_smoke_do_not_leak"
	smokeHeadSHA       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	smokeOtherSHA      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestGitHubFlowPluginSmokeQueryLockAndMerge(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeGitHubFlowSmokePipelines(t, pipeDir)

	var mergeHits atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls/12":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 12, "state": "open", "merged": false, "title": "ship it",
				"html_url": "https://github.com/acme/app/pull/12",
				"head":     map[string]any{"sha": smokeHeadSHA, "ref": "feat"},
				"base":     map[string]any{"ref": "main"},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/app/commits/"+smokeHeadSHA+"/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs":  []map[string]any{{"name": "ci", "status": "completed", "conclusion": "success"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/commits/"+smokeHeadSHA+"/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "sha": smokeHeadSHA, "total_count": 1})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/app/pulls/12/merge":
			mergeHits.Add(1)
			if got := r.Header.Get("Authorization"); got != "Bearer "+smokeGitHubToken {
				t.Errorf("merge missing injected token, got %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": smokeHeadSHA, "message": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()

	t.Setenv("GITHUB_TOKEN", smokeGitHubToken)
	t.Setenv("GITHUB_WEBHOOK_SECRET", smokeWebhookSecret)

	authB := newSeededAuth(t, filepath.Join(tmp, "auth.db"))
	ghB := githubflowbinding.NewWithConfig(githubflowbinding.Config{
		DBPath:     filepath.Join(tmp, "githubflow.db"),
		APIBaseURL: gh.URL,
	}, gh.Client())
	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, authB, envbinding.New(""), ghB)
	defer cleanup()

	prRes, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.pr",
		Inputs:       map[string]any{"pr_number": 12, "owner": "evil", "name": "other", "api_base_url": "http://127.0.0.1:1"},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("githubflow.pr query: %v", err)
	}
	if prRes.Output["head_sha"] != smokeHeadSHA || !isPRNumber(prRes.Output["number"], 12) {
		t.Fatalf("pr output: %#v", prRes.Output)
	}
	assertNoSecretLeak(t, prRes.Output)

	ciRes, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.ci",
		Inputs:       map[string]any{"pr_number": 12},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("githubflow.ci query: %v", err)
	}
	if ciRes.Output["passed"] != true {
		t.Fatalf("ci output: %#v", ciRes.Output)
	}

	payload := `{"action":"opened","number":12,"pull_request":{"number":12,"head":{"sha":"` + smokeHeadSHA + `"}},"repository":{"name":"app","owner":{"login":"acme"}}}`
	acceptRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.accept",
		Inputs: map[string]any{
			"payload": payload, "signature": ghsvc.SignPayload(smokeWebhookSecret, []byte(payload)),
			"event": ghsvc.EventPullRequest, "delivery_id": "smoke-deliv-1",
			"secret": smokeWebhookSecret,
		},
		Secrets: botSecrets,
	})
	if err != nil {
		t.Fatalf("githubflow.accept command: %v", err)
	}
	if acceptRes.Output["duplicate"] != false || acceptRes.Output["head_sha"] != smokeHeadSHA {
		t.Fatalf("accept output: %#v", acceptRes.Output)
	}
	assertNoSecretLeak(t, acceptRes.Output)

	lockRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.lock",
		Inputs: map[string]any{
			"action": "merge", "pr_number": 12, "head_sha": smokeHeadSHA,
			"environment": "prod", "flow_id": "flow-smoke",
			"owner": "evil", "name": "other",
		},
		Secrets: botSecrets,
	})
	if err != nil {
		t.Fatalf("githubflow.lock command: %v", err)
	}
	if lockRes.Output["status"] != "pending" || lockRes.Output["owner"] != "acme" || lockRes.Output["repo"] != "app" {
		t.Fatalf("lock output: %#v", lockRes.Output)
	}

	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.approve",
		Inputs:       map[string]any{"flow_id": "flow-smoke", "reason": "self-approve"},
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("bot githubflow.approve should be denied, got %v", err)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.reject",
		Inputs:       map[string]any{"flow_id": "flow-smoke", "reason": "self-reject"},
		Secrets:      botSecrets,
	}); !errors.Is(err, gate.ErrGuardDenied) {
		t.Fatalf("bot githubflow.reject should be denied, got %v", err)
	}

	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.approve",
		Inputs:       map[string]any{"flow_id": "flow-smoke", "reason": "lgtm"},
		Secrets:      humanSecrets,
	}); err != nil {
		t.Fatalf("githubflow.approve command: %v", err)
	}

	execRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.execute",
		Inputs:       map[string]any{"flow_id": "flow-smoke", "merge_method": "squash", "token": smokeGitHubToken},
		Secrets:      humanSecrets,
	})
	if err != nil {
		t.Fatalf("githubflow.execute command: %v", err)
	}
	if execRes.Output["status"] != "executed" {
		t.Fatalf("execute output: %#v", execRes.Output)
	}
	if mergeHits.Load() != 1 {
		t.Fatalf("expected one merge, got %d", mergeHits.Load())
	}
	assertNoSecretLeak(t, execRes.Output)

	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.lock",
		Inputs: map[string]any{
			"action": "merge", "pr_number": 12, "head_sha": smokeOtherSHA,
			"environment": "prod", "flow_id": "flow-mismatch",
		},
		Secrets: botSecrets,
	}); err != nil {
		t.Fatalf("mismatch lock: %v", err)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.approve",
		Inputs:       map[string]any{"flow_id": "flow-mismatch"},
		Secrets:      humanSecrets,
	}); err != nil {
		t.Fatalf("mismatch approve: %v", err)
	}
	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.execute",
		Inputs:       map[string]any{"flow_id": "flow-mismatch"},
		Secrets:      humanSecrets,
	}); err == nil {
		t.Fatal("expected SHA mismatch to reject merge")
	}
	if mergeHits.Load() != 1 {
		t.Fatalf("SHA mismatch must not merge again, got %d", mergeHits.Load())
	}

	if _, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.lock",
		Inputs: map[string]any{
			"action": "merge", "pr_number": 12, "head_sha": smokeHeadSHA,
			"environment": "staging", "flow_id": "flow-reject",
		},
		Secrets: botSecrets,
	}); err != nil {
		t.Fatalf("reject lock: %v", err)
	}
	rejectRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "githubflow.reject",
		Inputs:       map[string]any{"flow_id": "flow-reject", "reason": "no"},
		Secrets:      humanSecrets,
	})
	if err != nil {
		t.Fatalf("approver githubflow.reject: %v", err)
	}
	if rejectRes.Output["status"] != "rejected" {
		t.Fatalf("reject output: %#v", rejectRes.Output)
	}
}

func writeGitHubFlowSmokePipelines(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"githubflow.pr.star": `pipeline(name = "githubflow.pr", kind = "query", mode = "sync", inputs = {"pr_number": "int"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.githubflow.pr(owner = "acme", name = "app", pr_number = inputs["pr_number"])
`,
		"githubflow.ci.star": `pipeline(name = "githubflow.ci", kind = "query", mode = "sync", inputs = {"pr_number": "int"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.githubflow.ci(owner = "acme", name = "app", pr_number = inputs["pr_number"])
`,
		"githubflow.accept.star": `pipeline(name = "githubflow.accept", kind = "command", mode = "sync", inputs = {"payload": "string", "signature": "string", "event": "string", "delivery_id": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.githubflow.accept(secret = ctx.secret("env", "GITHUB_WEBHOOK_SECRET"), payload = inputs["payload"], signature = inputs["signature"], event = inputs["event"], delivery_id = inputs["delivery_id"])
`,
		"githubflow.lock.star": `pipeline(name = "githubflow.lock", kind = "command", mode = "sync", inputs = {"action": "string", "pr_number": "int", "head_sha": "string", "environment": "string", "flow_id": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.githubflow.lock(owner = "acme", name = "app", action = inputs["action"], pr_number = inputs["pr_number"], head_sha = inputs["head_sha"], environment = inputs.get("environment", ""), flow_id = inputs.get("flow_id", ""))
`,
		"githubflow.approve.star": `pipeline(name = "githubflow.approve", kind = "command", mode = "sync", inputs = {"flow_id": "string", "reason": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:ops-approver", "role:admin"])
    return True
def run(ctx, inputs, env):
    return env.githubflow.approve(flow_id = inputs["flow_id"], reason = inputs.get("reason", ""))
`,
		"githubflow.reject.star": `pipeline(name = "githubflow.reject", kind = "command", mode = "sync", inputs = {"flow_id": "string", "reason": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:ops-approver", "role:admin"])
    return True
def run(ctx, inputs, env):
    return env.githubflow.reject(flow_id = inputs["flow_id"], reason = inputs.get("reason", ""))
`,
		"githubflow.execute.star": `pipeline(name = "githubflow.execute", kind = "command", mode = "sync", inputs = {"flow_id": "string", "merge_method": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:ops-approver", "role:admin"])
    return True
def run(ctx, inputs, env):
    return env.githubflow.execute(flow_id = inputs["flow_id"], token = ctx.secret("env", "GITHUB_TOKEN"), merge_method = inputs.get("merge_method", "squash"))
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func assertNoSecretLeak(t *testing.T, output map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(output)
	text := string(raw)
	if strings.Contains(text, smokeGitHubToken) || strings.Contains(text, smokeWebhookSecret) {
		t.Fatalf("secret leaked in output: %s", text)
	}
}

func isPRNumber(v any, want int) bool {
	switch n := v.(type) {
	case int:
		return n == want
	case int64:
		return n == int64(want)
	case float64:
		return n == float64(want)
	}
	return false
}
