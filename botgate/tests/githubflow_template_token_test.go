package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	envbinding "github.com/SongZihuan/hbots/botgate/plugins/env"
	githubflowbinding "github.com/SongZihuan/hbots/botgate/plugins/githubflow"
)

func TestWorkspaceGitHubFlowQueryTemplatesPassToken(t *testing.T) {
	assertGitHubFlowQueryTemplatePassesToken(t, filepath.Join("..", "..", "hbots", "internal", "server", "workspace", "templates", "pipelines"))
}

func TestDemoGitHubFlowQueryTemplatesPassToken(t *testing.T) {
	assertGitHubFlowQueryTemplatePassesToken(t, filepath.Join("..", "..", "hbots", "internal", "demo", "resource", "pipelines"))
}

func assertGitHubFlowQueryTemplatePassesToken(t *testing.T, srcDir string) {
	t.Helper()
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
	for _, name := range []string{"githubflow.pr.star", "githubflow.ci.star"} {
		raw, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(raw)
		if !strings.Contains(src, `token = ctx.secret("env", "GITHUB_TOKEN")`) {
			t.Fatalf("%s must declare GITHUB_TOKEN SecretRef, got:\n%s", name, src)
		}
		if err := os.WriteFile(filepath.Join(pipeDir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var sawAuth atomic.Value
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example/demo/pulls/12":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 12, "state": "open", "merged": false, "title": "ship it",
				"html_url": "https://github.com/example/demo/pull/12",
				"head":     map[string]any{"sha": smokeHeadSHA, "ref": "feat"},
				"base":     map[string]any{"ref": "main"},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/example/demo/commits/"+smokeHeadSHA+"/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs":  []map[string]any{{"name": "ci", "status": "completed", "conclusion": "success"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example/demo/commits/"+smokeHeadSHA+"/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "sha": smokeHeadSHA, "total_count": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()

	t.Setenv("GITHUB_TOKEN", smokeGitHubToken)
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
		Inputs:       map[string]any{"pr_number": 12},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("githubflow.pr query: %v", err)
	}
	if prRes.Output["head_sha"] != smokeHeadSHA {
		t.Fatalf("pr output: %#v", prRes.Output)
	}
	if got, _ := sawAuth.Load().(string); got != "Bearer "+smokeGitHubToken {
		t.Fatalf("githubflow.pr must send GITHUB_TOKEN, got %q", got)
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
	if got, _ := sawAuth.Load().(string); got != "Bearer "+smokeGitHubToken {
		t.Fatalf("githubflow.ci must send GITHUB_TOKEN, got %q", got)
	}
	assertNoSecretLeak(t, ciRes.Output)
}
