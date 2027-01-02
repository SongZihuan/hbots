package tests_test

import (
	"bytes"
	"context"
	"errors"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/ops/client"
	"github.com/SongZihuan/hbots/hbots/internal/client/tui"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
)

func templateRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "templates", "github-pr-triage"))
	if err != nil {
		t.Fatalf("resolve template dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "config.yaml")); err != nil {
		t.Fatalf("template config.yaml missing at %s: %v", root, err)
	}
	return root
}

// TestTemplateGitHubPRTriageStaticValidate verifies that templates/github-pr-triage/
// passes hbots server validate (host.Validate) and that every .star pipeline parses cleanly.
func TestTemplateGitHubPRTriageStaticValidate(t *testing.T) {
	tplDir := templateRoot(t)
	home := t.TempDir()

	// Copy template config.yaml and pipelines/*.star into a fresh server home.
	cfgBytes, err := os.ReadFile(filepath.Join(tplDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read template config.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), cfgBytes, 0o600); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
	dstPipes := filepath.Join(home, "pipelines")
	if err := os.MkdirAll(dstPipes, 0o700); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(tplDir, "pipelines"))
	if err != nil {
		t.Fatalf("read template pipelines dir: %v", err)
	}
	var starCount int
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".star") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(tplDir, "pipelines", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		parsed, err := botgate.ValidatePipeline(e.Name(), string(src))
		if err != nil {
			t.Fatalf("ValidatePipeline(%s): %v", e.Name(), err)
		}
		if parsed.Name == "" {
			t.Fatalf("%s: empty pipeline name", e.Name())
		}
		if err := os.WriteFile(filepath.Join(dstPipes, e.Name()), src, 0o644); err != nil {
			t.Fatalf("copy %s: %v", e.Name(), err)
		}
		starCount++
	}
	if starCount < 10 {
		t.Fatalf("expected at least 10 template .star pipelines, got %d", starCount)
	}

	// host.Init generates required 32-byte key files without overwriting config.yaml.
	if err := app.Init(home); err != nil {
		t.Fatalf("host.Init: %v", err)
	}
	if err := app.Validate(home, ""); err != nil {
		t.Fatalf("app.Validate(templates/github-pr-triage): %v", err)
	}
}

// TestE2EGitHubPRTriageThreeEnds boots a real hbots server (Execution HTTP + /mcp + Ops HTTP),
// hot-pushes templates/github-pr-triage/ via Ops API, injects a mock GitHub TLS server + sealed token,
// and exercises all three triage branches plus the post-approval head_sha drift guard.
func TestE2EGitHubPRTriageThreeEnds(t *testing.T) {
	const testGitHubToken = "ghp_e2e_mock_secret_token_never_leak"
	const testRepo = "acme/demo-service"

	gh := newMockGitHub(t, testGitHubToken)

	execAddr := pickFreeAddr(t)
	opsAddr := pickFreeAddr(t)
	execBase := "http://" + execAddr
	opsBase := "http://" + opsAddr

	home := t.TempDir()
	for _, sub := range []string{"data", "keys", "pipelines"} {
		if err := os.MkdirAll(filepath.Join(home, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.sign", "secret.master", "secret.private"} {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "keys", name), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfgYAML := fmt.Sprintf(`workspace: .
kernel:
  pipelines_dir: ./pipelines
httpclient:
  timeout: 10s
  max_response_bytes: 2097152
server:
  http:
    addr: %q
    ops_addr: %q
    shutdown_timeout: 2s
`, execAddr, opsAddr)
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("app.Load: %v", err)
	}
	cfg.HTTP.Transport = gh.server.Client().Transport

	pm := opsapi.NewPairManager()
	srvCtx, srvCancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() { srvDone <- func() error { h, err := app.New(cfg); if err != nil { return err }; return h.ServeWithOptions(srvCtx, app.ServeOptions{Pair: pm}) }() }()
	t.Cleanup(func() {
		srvCancel()
		select {
		case err := <-srvDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("app Serve: %v", err)
			}
		case <-time.After(8 * time.Second):
			t.Error("ServeApp did not exit on shutdown")
		}
	})

	waitHealthz(t, execBase)

	// 1. Ops pairing: issue one-time pairing code and redeem via Ops HTTP client.
	pairCode := issuePairingCode(t, pm)
	anonOps, err := client.New(opsBase, "", 10*time.Second)
	if err != nil {
		t.Fatalf("ops.New: %v", err)
	}
	paired, err := anonOps.Pair(context.Background(), pairCode, "ops-admin")
	if err != nil {
		t.Fatalf("ops.Pair: %v", err)
	}
	adminToken := paired.Token
	opsClient, err := client.New(opsBase, adminToken, 10*time.Second)
	if err != nil {
		t.Fatalf("client.New(admin): %v", err)
	}

	// 2. Push & hot-reload all pipelines from templates/github-pr-triage/pipelines/ via Ops API.
	tplPipesDir := filepath.Join(templateRoot(t), "pipelines")
	entries, err := os.ReadDir(tplPipesDir)
	if err != nil {
		t.Fatalf("read template pipelines: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".star") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(tplPipesDir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		parsed, err := botgate.ValidatePipeline(e.Name(), string(raw))
		if err != nil {
			t.Fatalf("validate %s: %v", e.Name(), err)
		}
		if _, err := opsClient.PushPipeline(context.Background(), parsed.Name, string(raw)); err != nil {
			t.Fatalf("ops PushPipeline(%s): %v", parsed.Name, err)
		}
	}

	// 3. Inject test GitHub token via client-side sealed Ops secret API.
	if err := opsClient.SetSecret(context.Background(), "github_token", testGitHubToken); err != nil {
		t.Fatalf("ops SetSecret(github_token): %v", err)
	}

	// 4. Create Bot user & issue Bot token via Ops API.
	botUser, err := opsClient.CreateUser(context.Background(), "pr-delivery-bot", []string{"bot"})
	if err != nil {
		t.Fatalf("ops CreateUser(bot): %v", err)
	}
	botTok, err := opsClient.IssueToken(context.Background(), botUser.ID)
	if err != nil {
		t.Fatalf("ops IssueToken(bot): %v", err)
	}
	botToken := botTok.Token

	// 5. Initialize Bot MCP session and verify tools/list and guard enforcement.
	botMCP := newMCPClient(t, execBase, botToken)
	toolsBody := botMCP.listTools(t)
	for _, want := range []string{"github.pr.submit", "notify.pull", "auth.me"} {
		if !strings.Contains(toolsBody, want) {
			t.Fatalf("bot MCP tools/list missing %q: %s", want, toolsBody)
		}
	}
	// tools/list is not role-filtered; the execution-layer guard rejects unauthorized calls.
	status, denied, _ := botMCP.post(t, map[string]any{
		"jsonrpc": "2.0", "id": botMCP.nextID(), "method": "tools/call",
		"params": map[string]any{"name": "cmd", "arguments": map[string]any{"pipeline": "ticket.approve", "inputs": map[string]any{}}},
	})
	if status != http.StatusOK || !strings.Contains(denied, `"isError":true`) {
		t.Fatalf("bot cmd ticket.approve must be rejected by guard: %d %s", status, denied)
	}

	// Prepare human TUI workbench client using admin token against Execution HTTP.
	adminAPI := gateway.New(gateway.Config{
		BaseURL: execBase,
		Token:   adminToken,
		Timeout: 10 * time.Second,
	})
	workbenchAPI := &tui.HTTPWorkbenchClient{
		API:   adminAPI,
		Token: adminToken,
	}

	// --- Branch 1: Checks fail & unresolved review threads -> bundled return to Bot ---
	t.Run("branch1_failed_checks_and_unresolved_comments_returned", func(t *testing.T) {
		gh.setPR(testRepo, 101, &mockPR{
			Number:  101,
			Title:   "fix: flaky parser",
			HeadSHA: "sha-fail-101",
			CheckPolls: [][]mockCheckRun{
				// First poll still in_progress -> verifies cron continues polling until finished.
				{{Name: "unit-tests", Status: "in_progress", Conclusion: ""}},
				// Second poll completed with 2 failures and 1 pass.
				{
					{Name: "unit-tests", Status: "completed", Conclusion: "failure", Summary: "TestParse failed"},
					{Name: "lint", Status: "completed", Conclusion: "timed_out", Summary: "linter timeout"},
					{Name: "build", Status: "completed", Conclusion: "success", Summary: "ok"},
				},
			},
			ReviewThreads: []mockReviewThread{
				{
					ID:         "PRRT_unresolved_11",
					IsResolved: false,
					IsOutdated: false,
					Path:       "parser.go",
					Line:       42,
					Comments:   []mockThreadComment{{Author: "reviewer-a", Body: "Please handle empty input"}},
				},
				{
					ID:         "PRRT_resolved_12",
					IsResolved: true,
					IsOutdated: false,
					Path:       "parser.go",
					Line:       10,
					Comments:   []mockThreadComment{{Author: "reviewer-a", Body: "Already fixed"}},
				},
			},
			Reviews: []mockReview{
				{ID: 21, Author: "reviewer-b", State: "CHANGES_REQUESTED", Body: "Add regression test"},
			},
			Files: []mockFile{
				{Filename: "parser.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})

		subOut := botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":          testRepo,
			"pr_number":     101,
			"head_sha":      "sha-fail-101",
			"api_base_url":  gh.server.URL,
			"poll_interval": "40ms",
		})
		if strings.Contains(subOut, testGitHubToken) {
			t.Fatal("GitHub token leaked in submit response")
		}

		msg := waitBotInboxMessage(t, botMCP, "pr.triage.returned", 101, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		failedChecks, _ := payload["failed_checks"].([]any)
		unresolved, _ := payload["unresolved_comments"].([]any)
		if len(failedChecks) != 2 {
			t.Fatalf("failed_checks = %#v, want 2 bundled failures", failedChecks)
		}
		if len(unresolved) != 2 {
			t.Fatalf("unresolved_comments = %#v, want 2 bundled unresolved feedback items", unresolved)
		}
		if got := gh.mergeCalls(testRepo, 101); len(got) != 0 {
			t.Fatalf("expected zero merge calls for returned PR, got %#v", got)
		}
		if got := gh.checkPollCount(testRepo, "sha-fail-101"); got < 2 {
			t.Fatalf("expected >= 2 cron check polls, got %d", got)
		}
	})

	// --- Branch 2: Low-risk small change all green (with historical resolved thread + transient API error) -> automatic Merge & receipt ---
	t.Run("branch2_low_risk_auto_merge", func(t *testing.T) {
		gh.setPR(testRepo, 102, &mockPR{
			Number:  102,
			Title:   "docs: update quickstart",
			HeadSHA: "sha-low-102",
			// Inject one transient HTTP 500 on GET /pulls/102 after checks complete to verify
			// polling is NOT unregistered before triage succeeds.
			FailPRGetRemaining: 1,
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "queued", Conclusion: ""}},
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "all green"}},
			},
			ReviewThreads: []mockReviewThread{
				{
					ID:         "PRRT_hist_resolved_102",
					IsResolved: true,
					IsOutdated: true,
					Path:       "docs/quickstart.md",
					Line:       5,
					Comments:   []mockThreadComment{{Author: "reviewer-a", Body: "Fixed typo in previous commit"}},
				},
			},
			Files: []mockFile{
				{Filename: "docs/quickstart.md", Additions: 12, Deletions: 4, Changes: 16},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            102,
			"head_sha":             "sha-low-102",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 50,
			"sensitive_paths":      []string{".github/", "auth/", "secret/"},
			"poll_interval":        "40ms",
		})

		msg := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 102, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		if payload["auto_merged"] != true || payload["head_sha"] != "sha-low-102" {
			t.Fatalf("unexpected low-risk merge receipt: %#v", payload)
		}
		merges := gh.mergeCalls(testRepo, 102)
		if len(merges) != 1 || merges[0] != "sha-low-102" {
			t.Fatalf("merge calls for PR #102 = %#v, want [sha-low-102]", merges)
		}
		if gh.prGetCount(testRepo, 102) < 2 {
			t.Fatalf("expected cron retry after transient GET /pulls/102 failure, got %d requests", gh.prGetCount(testRepo, 102))
		}
	})

	// --- Branch 3a: High-risk / sensitive path -> ticket -> TUI WorkbenchModel approve -> SHA verified -> Merge ---
	t.Run("branch3a_high_risk_tui_approve_and_merge", func(t *testing.T) {
		gh.setPR(testRepo, 103, &mockPR{
			Number:  103,
			Title:   "feat(auth): tighten role guard",
			HeadSHA: "sha-high-103",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/policy.go", Additions: 25, Deletions: 5, Changes: 30},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            103,
			"head_sha":             "sha-high-103",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/", ".github/"},
			"poll_interval":        "40ms",
		})

		// Wait until pending approval ticket exists and async workflow has parked on ticket.decided.
		ticket := waitPendingTicketForPR(t, workbenchAPI, 103)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", ticket.ID)
		if got := gh.mergeCalls(testRepo, 103); len(got) != 0 {
			t.Fatalf("high-risk PR must not merge before approval, got %#v", got)
		}
		if snapSHA, _ := ticket.Snapshot["head_sha"].(string); snapSHA != "sha-high-103" {
			t.Fatalf("ticket snapshot head_sha = %q, want sha-high-103", snapSHA)
		}
		if strings.Contains(fmt.Sprint(ticket.Snapshot), testGitHubToken) {
			t.Fatal("GitHub token leaked into ticket snapshot")
		}

		// Drive real tui.WorkbenchModel to load tickets, inspect snapshot, and approve via 'a' -> 'y'.
		model := tui.NewWorkbench(context.Background(), tui.WorkbenchOptions{
			ServerURL: execBase,
			API:       workbenchAPI,
		})
		model = runTeaCmds(t, model, model.Init())
		view := model.View()
		if !strings.Contains(view, ticket.ID) || !strings.Contains(view, "sha-high-103") || !strings.Contains(view, "auth/policy.go") {
			t.Fatalf("TUI view missing ticket/snapshot details:\n%s", view)
		}

		// Select the target ticket if more than one pending ticket exists.
		// Here only PR #103 is pending, so press 'a' (confirm) then 'y' (submit approve).
		nextModel, cmd := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
		model = nextModel.(tui.WorkbenchModel)
		if cmd != nil {
			model = runTeaCmds(t, model, cmd)
		}
		if !strings.Contains(model.View(), "确认批准工单") {
			t.Fatalf("expected TUI approve confirmation prompt, got:\n%s", model.View())
		}
		prGetsBefore := gh.prGetCount(testRepo, 103)
		nextModel, cmd = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
		model = runTeaCmds(t, nextModel.(tui.WorkbenchModel), cmd)
		if !strings.Contains(model.View(), "已批准工单 "+ticket.ID) {
			t.Fatalf("expected TUI approved notice for %s, got:\n%s", ticket.ID, model.View())
		}

		// Verify secondary head_sha check + merge + Bot receipt.
		msg := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 103, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		if payload["auto_merged"] != false || payload["ticket_id"] != ticket.ID || payload["head_sha"] != "sha-high-103" {
			t.Fatalf("unexpected approved merge receipt: %#v", payload)
		}
		if gh.prGetCount(testRepo, 103) <= prGetsBefore {
			t.Fatalf("expected secondary GET /pulls/103 after approval to re-verify head_sha")
		}
		merges := gh.mergeCalls(testRepo, 103)
		if len(merges) != 1 || merges[0] != "sha-high-103" {
			t.Fatalf("merge calls for PR #103 = %#v, want [sha-high-103]", merges)
		}
	})

	// --- Branch 3b: Security boundary — head_sha drifts before approval merge -> REFUSE merge ---
	t.Run("branch3b_head_sha_drift_refuses_merge", func(t *testing.T) {
		gh.setPR(testRepo, 104, &mockPR{
			Number:  104,
			Title:   "refactor: large module cleanup",
			HeadSHA: "sha-drift-old",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "pkg/engine.go", Additions: 260, Deletions: 90, Changes: 350},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            104,
			"head_sha":             "sha-drift-old",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 100,
			"poll_interval":        "40ms",
		})

		ticket := waitPendingTicketForPR(t, workbenchAPI, 104)
		waitAdminInboxMessage(t, workbenchAPI, "pr.triage.approval_required", 104)
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_required", 104)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", ticket.ID)

		// Simulate force-push / new commit arriving on GitHub BEFORE admin clicks approve!
		gh.updateHeadSHA(testRepo, 104, "sha-drift-new")

		approved, err := workbenchAPI.ApproveTicket(context.Background(), ticket.ID, "lgtm")
		if err != nil {
			t.Fatalf("ApproveTicket(PR #104): %v", err)
		}
		if approved.Status != "approved" {
			t.Fatalf("approved ticket status = %q, want approved", approved.Status)
		}

		// Bot must receive explicit merge_rejected receipt; GitHub must receive ZERO merge requests.
		msg := waitBotInboxMessage(t, botMCP, "pr.triage.merge_rejected", 104, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		if payload["reason"] != "head_sha_changed" ||
			payload["expected_head_sha"] != "sha-drift-old" ||
			payload["actual_head_sha"] != "sha-drift-new" ||
			payload["ticket_id"] != ticket.ID {
			t.Fatalf("unexpected drift rejection payload: %#v", payload)
		}
		if got := gh.mergeCalls(testRepo, 104); len(got) != 0 {
			t.Fatalf("drifted PR MUST NOT be merged, got merge calls: %#v", got)
		}
		// Admin role inbox also receives the drift rejection alert.
		waitAdminInboxMessage(t, workbenchAPI, "pr.triage.merge_rejected", 104)
	})

	// --- Branch 3c: High-risk PR rejected via TUI -> approval_merge wakes immediately, no merge, receipt delivered ---
	t.Run("branch3c_high_risk_tui_reject_wakes_immediately", func(t *testing.T) {
		gh.setPR(testRepo, 105, &mockPR{
			Number:  105,
			Title:   "chore(secret): rotate signing key",
			HeadSHA: "sha-reject-105",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "secret/keys.go", Additions: 18, Deletions: 4, Changes: 22},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            105,
			"head_sha":             "sha-reject-105",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"secret/"},
			"approval_timeout":     "24h",
			"poll_interval":        "40ms",
		})

		ticket := waitPendingTicketForPR(t, workbenchAPI, 105)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", ticket.ID)

		// Drive real tui.WorkbenchModel to reject via 'x' -> reason -> Enter.
		model := tui.NewWorkbench(context.Background(), tui.WorkbenchOptions{
			ServerURL: execBase,
			API:       workbenchAPI,
		})
		model = runTeaCmds(t, model, model.Init())
		nextModel, cmd := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
		model = runTeaCmds(t, nextModel.(tui.WorkbenchModel), cmd)
		if !strings.Contains(model.View(), "驳回工单 "+ticket.ID) {
			t.Fatalf("expected TUI reject reason prompt, got:\n%s", model.View())
		}
		for _, r := range "needs security review" {
			nextModel, cmd = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			model = runTeaCmds(t, nextModel.(tui.WorkbenchModel), cmd)
		}
		nextModel, cmd = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
		model = runTeaCmds(t, nextModel.(tui.WorkbenchModel), cmd)
		if !strings.Contains(model.View(), "已驳回工单 "+ticket.ID) {
			t.Fatalf("expected TUI rejected notice for %s, got:\n%s", ticket.ID, model.View())
		}

		// Bot must receive approval_rejected receipt immediately (not waiting 24h timeout).
		msg := waitBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 105, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		if payload["ticket_id"] != ticket.ID || payload["head_sha"] != "sha-reject-105" || payload["reason"] != "needs security review" {
			t.Fatalf("unexpected rejection receipt payload: %#v", payload)
		}
		// Verify approval_merge workflow actually exited and released its event watch immediately.
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", ticket.ID)
		waitForApprovalMergeCompleted(t, cfg.Kernel.DBPath, "sha-reject-105")
		if got := gh.mergeCalls(testRepo, 105); len(got) != 0 {
			t.Fatalf("rejected PR MUST NOT be merged, got merge calls: %#v", got)
		}
	})

	// --- Branch 4a: Multi-page check-runs, GraphQL reviewThreads & reviews -> page-2 items detected ---
	t.Run("branch4a_pagination_checks_and_review_threads", func(t *testing.T) {
		reviews := make([]mockReview, 0, 101)
		for i := 1; i <= 100; i++ {
			reviews = append(reviews, mockReview{
				ID:     1000 + i,
				Author: fmt.Sprintf("commenter-%03d", i),
				State:  "COMMENTED",
				Body:   "nit",
			})
		}
		// 101st review is on page 2 (per_page=100) and requests changes!
		reviews = append(reviews, mockReview{
			ID:     2001,
			Author: "reviewer-page2",
			State:  "CHANGES_REQUESTED",
			Body:   "page 2 change request",
		})
		gh.setPR(testRepo, 106, &mockPR{
			Number:         106,
			Title:          "feat: large check matrix",
			HeadSHA:        "sha-paged-106",
			CheckPageSize:  2,
			ThreadPageSize: 1,
			CheckPolls: [][]mockCheckRun{
				{
					{Name: "check-p1-a", Status: "completed", Conclusion: "success", Summary: "ok"},
					{Name: "check-p1-b", Status: "completed", Conclusion: "success", Summary: "ok"},
					// Page 2 has the failing check-run!
					{Name: "check-p2-fail", Status: "completed", Conclusion: "failure", Summary: "page 2 failure"},
				},
			},
			ReviewThreads: []mockReviewThread{
				// Page 1 thread is already resolved.
				{
					ID:         "PRRT_p1_resolved",
					IsResolved: true,
					IsOutdated: false,
					Path:       "a.go",
					Line:       1,
					Comments:   []mockThreadComment{{Author: "reviewer-a", Body: "done"}},
				},
				// Page 2 thread is unresolved!
				{
					ID:         "PRRT_p2_unresolved",
					IsResolved: false,
					IsOutdated: false,
					Path:       "b.go",
					Line:       99,
					Comments:   []mockThreadComment{{Author: "reviewer-b", Body: "page 2 unresolved issue"}},
				},
			},
			Reviews: reviews,
			Files: []mockFile{
				{Filename: "b.go", Additions: 5, Deletions: 1, Changes: 6},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":          testRepo,
			"pr_number":     106,
			"head_sha":      "sha-paged-106",
			"api_base_url":  gh.server.URL,
			"poll_interval": "40ms",
		})

		msg := waitBotInboxMessage(t, botMCP, "pr.triage.returned", 106, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		failedChecks, _ := payload["failed_checks"].([]any)
		unresolved, _ := payload["unresolved_comments"].([]any)
		if len(failedChecks) != 1 || failedChecks[0].(map[string]any)["name"] != "check-p2-fail" {
			t.Fatalf("failed_checks = %#v, want page-2 check-p2-fail", failedChecks)
		}
		if len(unresolved) != 2 ||
			unresolved[0].(map[string]any)["id"] != "PRRT_p2_unresolved" ||
			unresolved[1].(map[string]any)["author"] != "reviewer-page2" {
			t.Fatalf("unresolved_comments = %#v, want page-2 PRRT_p2_unresolved + page-2 review", unresolved)
		}
		if got := gh.mergeCalls(testRepo, 106); len(got) != 0 {
			t.Fatalf("expected zero merge calls for PR #106, got %#v", got)
		}
	})

	// --- Branch 4b: Multi-page changed files (101 files, sensitive path only on page 2) -> requires approval ---
	t.Run("branch4b_pagination_sensitive_file_on_page2", func(t *testing.T) {
		files := make([]mockFile, 0, 101)
		for i := 1; i <= 100; i++ {
			files = append(files, mockFile{
				Filename:  fmt.Sprintf("docs/note-%03d.md", i),
				Additions: 1,
				Deletions: 0,
				Changes:   1,
			})
		}
		// 101st file is on page 2 (per_page=100) and touches a sensitive path!
		files = append(files, mockFile{
			Filename:  "auth/page2_guard.go",
			Additions: 1,
			Deletions: 0,
			Changes:   1,
		})

		gh.setPR(testRepo, 107, &mockPR{
			Number:  107,
			Title:   "docs: bulk notes plus auth guard on page 2",
			HeadSHA: "sha-paged-files-107",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: files,
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            107,
			"head_sha":             "sha-paged-files-107",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 500,
			"sensitive_paths":      []string{"auth/"},
			"poll_interval":        "40ms",
		})

		ticket := waitPendingTicketForPR(t, workbenchAPI, 107)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", ticket.ID)
		if got := gh.mergeCalls(testRepo, 107); len(got) != 0 {
			t.Fatalf("PR #107 with sensitive file on page 2 MUST NOT auto-merge, got %#v", got)
		}
		touched, _ := ticket.Snapshot["touched_sensitive"].([]any)
		if len(touched) != 1 || touched[0] != "auth/page2_guard.go" {
			t.Fatalf("ticket snapshot touched_sensitive = %#v, want [auth/page2_guard.go]", touched)
		}
		// Cleanly reject ticket so the async workflow exits before server shutdown.
		if _, err := workbenchAPI.RejectTicket(context.Background(), ticket.ID, "cleanup"); err != nil {
			t.Fatalf("RejectTicket(PR #107): %v", err)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", ticket.ID)
	})

	// --- Branch 5a: Retried poll on already-merged or closed PR is idempotent (no second merge / merge_failed) ---
	t.Run("branch5a_retried_poll_already_merged_and_closed_pr", func(t *testing.T) {
		gh.setPR(testRepo, 108, &mockPR{
			Number:         108,
			Title:          "docs: already merged before retry",
			HeadSHA:        "sha-merged-108",
			State:          "closed",
			Merged:         true,
			MergeCommitSHA: "merged-sha-108",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "README.md", Additions: 2, Deletions: 1, Changes: 3},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":          testRepo,
			"pr_number":     108,
			"head_sha":      "sha-merged-108",
			"api_base_url":  gh.server.URL,
			"poll_interval": "40ms",
		})

		msg := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 108, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		if payload["already_merged"] != true || payload["auto_merged"] != false || payload["merge_sha"] != "merged-sha-108" || payload["head_sha"] != "sha-merged-108" {
			t.Fatalf("unexpected already-merged receipt: %#v", payload)
		}
		if got := gh.mergeCalls(testRepo, 108); len(got) != 0 {
			t.Fatalf("already-merged PR retry MUST NOT call merge API again, got %#v", got)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 108)

		// Already-merged PR whose current head.sha differs from the locked head_sha (force-pushed
		// and merged a different commit) MUST NOT emit pr.triage.merged; it must emit
		// pr.triage.merged_different_sha with both locked_head_sha and current_head_sha.
		gh.setPR(testRepo, 115, &mockPR{
			Number:         115,
			Title:          "docs: force-pushed and merged different sha",
			HeadSHA:        "sha-merged-other-115",
			CheckHeadSHA:   "sha-locked-115",
			State:          "closed",
			Merged:         true,
			MergeCommitSHA: "merged-other-115",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "README.md", Additions: 2, Deletions: 1, Changes: 3},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":          testRepo,
			"pr_number":     115,
			"head_sha":      "sha-locked-115",
			"api_base_url":  gh.server.URL,
			"poll_interval": "40ms",
		})

		diffMsg := waitBotInboxMessage(t, botMCP, "pr.triage.merged_different_sha", 115, testGitHubToken)
		diffPayload, _ := diffMsg["payload"].(map[string]any)
		if diffPayload["locked_head_sha"] != "sha-locked-115" ||
			diffPayload["current_head_sha"] != "sha-merged-other-115" ||
			diffPayload["merge_sha"] != "merged-other-115" ||
			diffPayload["already_merged"] != true ||
			diffPayload["reason"] != "head_sha_changed" {
			t.Fatalf("unexpected merged_different_sha receipt: %#v", diffPayload)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merged", 115)
		if got := gh.mergeCalls(testRepo, 115); len(got) != 0 {
			t.Fatalf("merged-different-sha PR MUST NOT call merge API, got %#v", got)
		}

		// Closed (unmerged) PR should emit pr.triage.closed and unregister without merge attempts.
		gh.setPR(testRepo, 109, &mockPR{
			Number:  109,
			Title:   "chore: closed without merge",
			HeadSHA: "sha-closed-109",
			State:   "closed",
			Merged:  false,
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "README.md", Additions: 2, Deletions: 1, Changes: 3},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":          testRepo,
			"pr_number":     109,
			"head_sha":      "sha-closed-109",
			"api_base_url":  gh.server.URL,
			"poll_interval": "40ms",
		})

		closedMsg := waitBotInboxMessage(t, botMCP, "pr.triage.closed", 109, testGitHubToken)
		closedPayload, _ := closedMsg["payload"].(map[string]any)
		if closedPayload["state"] != "closed" || closedPayload["head_sha"] != "sha-closed-109" {
			t.Fatalf("unexpected closed receipt: %#v", closedPayload)
		}
		if got := gh.mergeCalls(testRepo, 109); len(got) != 0 {
			t.Fatalf("closed PR MUST NOT call merge API, got %#v", got)
		}
	})

	// --- Branch 5b: High-risk PR poll retry MUST NOT create duplicate approval tickets ---
	t.Run("branch5b_retried_poll_high_risk_no_duplicate_ticket", func(t *testing.T) {
		gh.setPR(testRepo, 110, &mockPR{
			Number:  110,
			Title:   "feat(auth): idempotent ticket creation",
			HeadSHA: "sha-high-retry-110",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/idempotent.go", Additions: 12, Deletions: 2, Changes: 14},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            110,
			"head_sha":             "sha-high-retry-110",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"poll_interval":        "40ms",
		})

		ticket := waitPendingTicketForPR(t, workbenchAPI, 110)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", ticket.ID)

		// Simulate a retried github.pr.poll execution for the exact same (repo, pr_number, head_sha).
		resp, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            110,
			"head_sha":             "sha-high-retry-110",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("manual retry github.pr.poll: %v", err)
		}
		var pollRes struct {
			Output map[string]any `json:"output"`
		}
		if err := resp.Decode(&pollRes); err != nil {
			t.Fatalf("decode poll retry output: %v", err)
		}
		if pollRes.Output["action"] != "approval_requested" ||
			pollRes.Output["already_requested"] != true ||
			pollRes.Output["ticket_id"] != ticket.ID {
			t.Fatalf("unexpected idempotent poll output: %#v", pollRes.Output)
		}

		// Verify strictly one ticket exists for PR #110 while pending.
		if got := countTicketsForPR(t, adminAPI, testRepo, 110, "sha-high-retry-110"); got != 1 {
			t.Fatalf("ticket count for PR #110 = %d, want 1", got)
		}
		// Reject the first ticket (terminal state). Subsequent re-submission / poll for the
		// same (repo, pr_number, head_sha) MUST NOT be blocked by the terminal ticket and
		// must create a fresh pending approval ticket + trigger github.pr.approval_merge.
		if _, err := workbenchAPI.RejectTicket(context.Background(), ticket.ID, "initial rejection"); err != nil {
			t.Fatalf("RejectTicket(PR #110): %v", err)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", ticket.ID)
		waitBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 110, testGitHubToken)

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            110,
			"head_sha":             "sha-high-retry-110",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"poll_interval":        "40ms",
		})
		ticket2 := waitPendingTicketForPR(t, workbenchAPI, 110)
		if ticket2.ID == ticket.ID {
			t.Fatalf("expected a fresh ticket after prior terminal rejection, got same id %s", ticket2.ID)
		}
		if got := countTicketsForPR(t, adminAPI, testRepo, 110, "sha-high-retry-110"); got != 2 {
			t.Fatalf("ticket count for PR #110 after recovery = %d, want 2", got)
		}
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", ticket2.ID)

		if _, err := workbenchAPI.ApproveTicket(context.Background(), ticket2.ID, "recovered and approved"); err != nil {
			t.Fatalf("ApproveTicket(PR #110 recovery): %v", err)
		}
		mergedMsg := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 110, testGitHubToken)
		mergedPayload, _ := mergedMsg["payload"].(map[string]any)
		if mergedPayload["ticket_id"] != ticket2.ID || mergedPayload["auto_merged"] != false {
			t.Fatalf("unexpected recovery merge receipt: %#v", mergedPayload)
		}
		if got := gh.mergeCalls(testRepo, 110); len(got) != 1 || got[0] != "sha-high-retry-110" {
			t.Fatalf("merge calls for PR #110 = %#v, want [sha-high-retry-110]", got)
		}
	})

	// --- Branch 5c: Enterprise /api/v3 automatically maps GraphQL endpoint to /api/graphql ---
	t.Run("branch5c_enterprise_api_v3_maps_to_api_graphql", func(t *testing.T) {
		gh.setPR(testRepo, 111, &mockPR{
			Number:  111,
			Title:   "fix: enterprise graphql endpoint",
			HeadSHA: "sha-ghe-111",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			ReviewThreads: []mockReviewThread{
				{
					ID:         "PRRT_ghe_unresolved_111",
					IsResolved: false,
					IsOutdated: false,
					Path:       "service.go",
					Line:       18,
					Comments:   []mockThreadComment{{Author: "ghe-reviewer", Body: "Please add context timeout"}},
				},
			},
			Files: []mockFile{
				{Filename: "service.go", Additions: 5, Deletions: 2, Changes: 7},
			},
		})

		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":          testRepo,
			"pr_number":     111,
			"head_sha":      "sha-ghe-111",
			"api_base_url":  gh.server.URL + "/api/v3/",
			"poll_interval": "40ms",
		})

		msg := waitBotInboxMessage(t, botMCP, "pr.triage.returned", 111, testGitHubToken)
		payload, _ := msg["payload"].(map[string]any)
		unresolved, _ := payload["unresolved_comments"].([]any)
		if len(unresolved) != 1 || unresolved[0].(map[string]any)["id"] != "PRRT_ghe_unresolved_111" {
			t.Fatalf("unexpected enterprise unresolved_comments: %#v", unresolved)
		}
		gqlPaths := gh.graphqlPathsFor(testRepo, 111)
		if len(gqlPaths) == 0 || gqlPaths[0] != "/api/graphql" {
			t.Fatalf("enterprise GraphQL paths = %#v, want [/api/graphql]", gqlPaths)
		}
	})

	// --- Branch 5d: Idempotent ticket.approve / ticket.reject re-emit ticket.decided + timeout recheck ---
	t.Run("branch5d_idempotent_decision_reemit_and_timeout_recheck", func(t *testing.T) {
		// 1) Simulate ticket approved in DB while emit_event("ticket.decided") was lost;
		//    retrying ticket.approve must succeed idempotently and wake github.pr.approval_merge.
		gh.setPR(testRepo, 112, &mockPR{
			Number:  112,
			Title:   "feat(auth): recover lost approve event",
			HeadSHA: "sha-reemit-approve-112",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/reemit_approve.go", Additions: 8, Deletions: 2, Changes: 10},
			},
		})
		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            112,
			"head_sha":             "sha-reemit-approve-112",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "24h",
			"poll_interval":        "40ms",
		})
		tkApprove := waitPendingTicketForPR(t, workbenchAPI, 112)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tkApprove.ID)

		forceTicketStatusInDB(t, cfg.Ticket.DBPath, tkApprove.ID, "approved", "ops-admin", "")
		resApprove, err := workbenchAPI.ApproveTicket(context.Background(), tkApprove.ID, "retry-approve")
		if err != nil {
			t.Fatalf("idempotent ApproveTicket retry failed: %v", err)
		}
		if resApprove.Status != "approved" {
			t.Fatalf("idempotent ApproveTicket status = %q, want approved", resApprove.Status)
		}
		msgApprove := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 112, testGitHubToken)
		payloadApprove, _ := msgApprove["payload"].(map[string]any)
		if payloadApprove["ticket_id"] != tkApprove.ID || payloadApprove["auto_merged"] != false {
			t.Fatalf("unexpected merged receipt after idempotent approve: %#v", payloadApprove)
		}
		if got := gh.mergeCalls(testRepo, 112); len(got) != 1 || got[0] != "sha-reemit-approve-112" {
			t.Fatalf("merge calls for PR #112 = %#v, want [sha-reemit-approve-112]", got)
		}
		// Cross-state reject on an already-approved ticket must still fail.
		if _, err := workbenchAPI.RejectTicket(context.Background(), tkApprove.ID, "invalid-flip"); err == nil {
			t.Fatalf("RejectTicket on already-approved ticket %s must fail", tkApprove.ID)
		}

		// 2) Simulate ticket rejected in DB while emit_event("ticket.decided") was lost;
		//    retrying ticket.reject must succeed idempotently and wake github.pr.approval_merge.
		gh.setPR(testRepo, 113, &mockPR{
			Number:  113,
			Title:   "feat(auth): recover lost reject event",
			HeadSHA: "sha-reemit-reject-113",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/reemit_reject.go", Additions: 8, Deletions: 2, Changes: 10},
			},
		})
		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            113,
			"head_sha":             "sha-reemit-reject-113",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "24h",
			"poll_interval":        "40ms",
		})
		tkReject := waitPendingTicketForPR(t, workbenchAPI, 113)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tkReject.ID)

		forceTicketStatusInDB(t, cfg.Ticket.DBPath, tkReject.ID, "rejected", "ops-admin", "")
		resReject, err := workbenchAPI.RejectTicket(context.Background(), tkReject.ID, "retry-reject")
		if err != nil {
			t.Fatalf("idempotent RejectTicket retry failed: %v", err)
		}
		if resReject.Status != "rejected" {
			t.Fatalf("idempotent RejectTicket status = %q, want rejected", resReject.Status)
		}
		msgReject := waitBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 113, testGitHubToken)
		payloadReject, _ := msgReject["payload"].(map[string]any)
		if payloadReject["ticket_id"] != tkReject.ID || payloadReject["reason"] != "retry-reject" {
			t.Fatalf("unexpected rejection receipt after idempotent reject: %#v", payloadReject)
		}
		if got := gh.mergeCalls(testRepo, 113); len(got) != 0 {
			t.Fatalf("rejected PR #113 MUST NOT merge, got %#v", got)
		}

		// 3) Timeout branch in github.pr.approval_merge re-checks ticket.get:
		//    if ticket was already approved without waking event, merge instead of sending timeout.
		gh.setPR(testRepo, 114, &mockPR{
			Number:  114,
			Title:   "feat(auth): timeout recheck sees approved ticket",
			HeadSHA: "sha-timeout-recheck-114",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/timeout_recheck.go", Additions: 8, Deletions: 2, Changes: 10},
			},
		})
		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            114,
			"head_sha":             "sha-timeout-recheck-114",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "250ms",
			"poll_interval":        "40ms",
		})
		tkTimeout := waitPendingTicketForPR(t, workbenchAPI, 114)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tkTimeout.ID)

		forceTicketStatusInDB(t, cfg.Ticket.DBPath, tkTimeout.ID, "approved", "ops-admin", "")
		msgTimeoutMerge := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 114, testGitHubToken)
		payloadTimeoutMerge, _ := msgTimeoutMerge["payload"].(map[string]any)
		if payloadTimeoutMerge["ticket_id"] != tkTimeout.ID || payloadTimeoutMerge["auto_merged"] != false {
			t.Fatalf("unexpected timeout-recheck merge receipt: %#v", payloadTimeoutMerge)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 114)
		if got := gh.mergeCalls(testRepo, 114); len(got) != 1 || got[0] != "sha-timeout-recheck-114" {
			t.Fatalf("merge calls for PR #114 = %#v, want [sha-timeout-recheck-114]", got)
		}

		// 4) Timeout branch in github.pr.approval_merge re-checks ticket.get for a rejected
		//    ticket and preserves the approver's decision_note as reason/note in the receipt.
		gh.setPR(testRepo, 116, &mockPR{
			Number:  116,
			Title:   "feat(auth): timeout recheck preserves rejection reason",
			HeadSHA: "sha-timeout-reject-116",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/timeout_reject.go", Additions: 8, Deletions: 2, Changes: 10},
			},
		})
		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            116,
			"head_sha":             "sha-timeout-reject-116",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "250ms",
			"poll_interval":        "40ms",
		})
		tkTimeoutReject := waitPendingTicketForPR(t, workbenchAPI, 116)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tkTimeoutReject.ID)

		forceTicketStatusInDB(t, cfg.Ticket.DBPath, tkTimeoutReject.ID, "rejected", "ops-admin", "missing threat model review")
		msgTimeoutReject := waitBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 116, testGitHubToken)
		payloadTimeoutReject, _ := msgTimeoutReject["payload"].(map[string]any)
		if payloadTimeoutReject["ticket_id"] != tkTimeoutReject.ID ||
			payloadTimeoutReject["decided_by"] != "ops-admin" ||
			payloadTimeoutReject["reason"] != "missing threat model review" ||
			payloadTimeoutReject["note"] != "missing threat model review" {
			t.Fatalf("unexpected timeout-recheck rejection receipt: %#v", payloadTimeoutReject)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 116)
		if got := gh.mergeCalls(testRepo, 116); len(got) != 0 {
			t.Fatalf("rejected PR #116 MUST NOT merge, got %#v", got)
		}
	})

	// --- Branch 5e: Latest-ticket authority: poll direct merge for approved, old pending non-blocking, superseded approval_merge ---
	t.Run("branch5e_latest_ticket_authority_and_superseded_approval_merge", func(t *testing.T) {
		// (a) Latest ticket is approved and no active github.pr.approval_merge is running:
		//     github.pr.poll retry MUST directly execute idempotent merge and return merged
		//     (rather than relying on re-emitting ticket.decided to a possibly dead workflow).
		gh.setPR(testRepo, 117, &mockPR{
			Number:  117,
			Title:   "feat(auth): approved ticket poll retry merges directly without active workflow",
			HeadSHA: "sha-approved-poll-117",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/approved_poll.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})
		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            117,
			"head_sha":             "sha-approved-poll-117",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "200ms",
			"poll_interval":        "40ms",
		})
		// Wait until the initial approval_merge workflow times out and exits completely,
		// leaving zero active approval_merge workflows while the ticket remains pending.
		waitBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 117, testGitHubToken)
		waitForApprovalMergeCompleted(t, cfg.Kernel.DBPath, "sha-approved-poll-117")
		tk117 := waitPendingTicketForPR(t, workbenchAPI, 117)
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk117.ID)

		// Approve the ticket after approval_merge has already exited: no workflow is listening,
		// so PR #117 remains unmerged until github.pr.poll runs again.
		approved117, err := workbenchAPI.ApproveTicket(context.Background(), tk117.ID, "late approve after workflow exit")
		if err != nil {
			t.Fatalf("ApproveTicket(PR #117): %v", err)
		}
		if approved117.Status != "approved" || approved117.DecidedBy == "" {
			t.Fatalf("unexpected approved ticket(PR #117): %+v", approved117)
		}
		if got := gh.mergeCalls(testRepo, 117); len(got) != 0 {
			t.Fatalf("PR #117 should not merge without active approval_merge before poll retry, got %#v", got)
		}

		// Retry github.pr.poll for the same (repo, pr_number, head_sha):
		// must directly execute idempotent merge and emit pr.triage.merged.
		resp117, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            117,
			"head_sha":             "sha-approved-poll-117",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("manual retry github.pr.poll(PR #117): %v", err)
		}
		var poll117 struct {
			Output map[string]any `json:"output"`
		}
		if err := resp117.Decode(&poll117); err != nil {
			t.Fatalf("decode poll retry output(PR #117): %v", err)
		}
		if poll117.Output["action"] != "merged" ||
			poll117.Output["auto_merged"] != false ||
			poll117.Output["ticket_id"] != tk117.ID ||
			poll117.Output["approved_by"] != approved117.DecidedBy {
			t.Fatalf("unexpected poll direct-merge output(PR #117): %#v", poll117.Output)
		}
		if got := countTicketsForPR(t, adminAPI, testRepo, 117, "sha-approved-poll-117"); got != 1 {
			t.Fatalf("ticket count for PR #117 = %d, want 1 (must not create duplicate ticket)", got)
		}
		msg117 := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 117, testGitHubToken)
		payload117, _ := msg117["payload"].(map[string]any)
		if payload117["ticket_id"] != tk117.ID || payload117["approved_by"] != approved117.DecidedBy || payload117["auto_merged"] != false {
			t.Fatalf("unexpected merged receipt after poll direct merge(PR #117): %#v", payload117)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 117)
		if got := gh.mergeCalls(testRepo, 117); len(got) != 1 || got[0] != "sha-approved-poll-117" {
			t.Fatalf("merge calls for PR #117 = %#v, want [sha-approved-poll-117]", got)
		}

		// (b) Historical older pending ticket MUST NOT block github.pr.poll when the latest
		//     ticket for the same (repo, pr_number, head_sha) is already rejected.
		gh.setPR(testRepo, 120, &mockPR{
			Number:  120,
			Title:   "feat(auth): latest rejected ticket unblocks new round despite old pending ticket",
			HeadSHA: "sha-old-pending-new-rejected-120",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/old_pending_unblocked.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})
		if _, err := adminAPI.Command(context.Background(), "github.pr.approval_merge", map[string]any{
			"repo":                 testRepo,
			"pr_number":            120,
			"head_sha":             "sha-old-pending-new-rejected-120",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("start old approval_merge(PR #120): %v", err)
		}
		tk120Old := waitPendingTicketForPR(t, workbenchAPI, 120)
		oldRunID120 := waitForEventWatchRunID(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk120Old.ID)

		if _, err := adminAPI.Command(context.Background(), "github.pr.approval_merge", map[string]any{
			"repo":                 testRepo,
			"pr_number":            120,
			"head_sha":             "sha-old-pending-new-rejected-120",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("start second approval_merge(PR #120): %v", err)
		}
		tk120Mid := waitPendingTicketForPRExcluding(t, workbenchAPI, 120, tk120Old.ID)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk120Mid.ID)

		// Reject the latest ticket while tk120Old remains pending in the store.
		if _, err := workbenchAPI.RejectTicket(context.Background(), tk120Mid.ID, "reject latest round"); err != nil {
			t.Fatalf("RejectTicket(PR #120 mid): %v", err)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk120Mid.ID)
		waitBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 120, testGitHubToken)

		// github.pr.poll only considers the latest ticket (tk120Mid, rejected), so it MUST
		// open a fresh approval round instead of being blocked by historical pending tk120Old.
		resp120, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            120,
			"head_sha":             "sha-old-pending-new-rejected-120",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("manual github.pr.poll(PR #120): %v", err)
		}
		var poll120 struct {
			Output map[string]any `json:"output"`
		}
		if err := resp120.Decode(&poll120); err != nil {
			t.Fatalf("decode poll output(PR #120): %v", err)
		}
		if poll120.Output["action"] != "approval_requested" || poll120.Output["already_requested"] == true {
			t.Fatalf("poll MUST open a new approval round when latest ticket is rejected, got: %#v", poll120.Output)
		}
		adminMe, err := adminAPI.Query(context.Background(), "auth.me", nil)
		if err != nil {
			t.Fatalf("admin auth.me: %v", err)
		}
		var adminIdentity struct {
			Output map[string]any `json:"output"`
		}
		if err := adminMe.Decode(&adminIdentity); err != nil {
			t.Fatalf("decode admin auth.me: %v", err)
		}
		adminID, _ := adminIdentity.Output["id"].(string)
		if adminID == "" {
			t.Fatalf("admin auth.me missing id: %#v", adminIdentity.Output)
		}
		tk120Latest := waitPendingTicketForPRExcluding(t, workbenchAPI, 120, tk120Old.ID)
		if tk120Latest.ID == tk120Old.ID || tk120Latest.ID == tk120Mid.ID {
			t.Fatalf("expected fresh 3rd ticket for PR #120, got %s", tk120Latest.ID)
		}
		if got := countTicketsForPR(t, adminAPI, testRepo, 120, "sha-old-pending-new-rejected-120"); got != 3 {
			t.Fatalf("ticket count for PR #120 = %d, want 3", got)
		}
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk120Latest.ID)
		assertApprovalMergeActor(t, cfg.Kernel.DBPath, "sha-old-pending-new-rejected-120", adminID)

		if _, err := workbenchAPI.ApproveTicket(context.Background(), tk120Latest.ID, "approved third round"); err != nil {
			t.Fatalf("ApproveTicket(PR #120 latest): %v", err)
		}
		msg120 := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 120, testGitHubToken)
		payload120, _ := msg120["payload"].(map[string]any)
		if payload120["ticket_id"] != tk120Latest.ID || payload120["auto_merged"] != false {
			t.Fatalf("unexpected merged receipt(PR #120): %#v", payload120)
		}
		if got := gh.mergeCalls(testRepo, 120); len(got) != 1 || got[0] != "sha-old-pending-new-rejected-120" {
			t.Fatalf("merge calls for PR #120 = %#v, want [sha-old-pending-new-rejected-120]", got)
		}

		// Cleanly wake historical tk120Old so its superseded approval_merge exits before shutdown
		// without calling merge again.
		if _, err := workbenchAPI.ApproveTicket(context.Background(), tk120Old.ID, "late approve on historical ticket"); err != nil {
			t.Fatalf("ApproveTicket(PR #120 old): %v", err)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk120Old.ID)
		waitForRunCompleted(t, cfg.Kernel.DBPath, oldRunID120)
		if got := gh.mergeCalls(testRepo, 120); len(got) != 1 {
			t.Fatalf("superseded old approval_merge(PR #120) MUST NOT merge again, got %#v", got)
		}

		// (c-1) Timeout recheck path when old rejected ticket is superseded by a newer ticket for the
		//       same (repo, pr_number, head_sha): old github.pr.approval_merge exits as superseded and
		//       MUST NOT emit stale pr.triage.approval_rejected or pr.triage.approval_timeout.
		gh.setPR(testRepo, 118, &mockPR{
			Number:  118,
			Title:   "feat(auth): superseded rejected ticket does not emit stale receipt",
			HeadSHA: "sha-superseded-reject-118",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/superseded_reject.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})
		botMCP.callTool(t, "cmd", "github.pr.submit", map[string]any{
			"repo":                 testRepo,
			"pr_number":            118,
			"head_sha":             "sha-superseded-reject-118",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "2s",
			"poll_interval":        "40ms",
		})
		tk118Old := waitPendingTicketForPR(t, workbenchAPI, 118)
		oldRunID118 := waitForEventWatchRunID(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk118Old.ID)

		// Force old ticket rejected without delivering ticket.decided, then trigger a new poll
		// that creates a superseding ticket before the old workflow's timeout fires.
		forceTicketStatusInDB(t, cfg.Ticket.DBPath, tk118Old.ID, "rejected", "ops-admin", "stale rejection")
		if _, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            118,
			"head_sha":             "sha-superseded-reject-118",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("manual github.pr.poll(PR #118 new round): %v", err)
		}
		tk118New := waitPendingTicketForPRExcluding(t, workbenchAPI, 118, tk118Old.ID)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk118New.ID)

		// Wait for old approval_merge to wake via timeout recheck and exit cleanly as superseded.
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk118Old.ID)
		waitForRunCompleted(t, cfg.Kernel.DBPath, oldRunID118)
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 118)
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 118)
		if got := gh.mergeCalls(testRepo, 118); len(got) != 0 {
			t.Fatalf("PR #118 must not merge before newer ticket approval, got %#v", got)
		}

		// Approving the newer ticket proceeds normally and merges once.
		if _, err := workbenchAPI.ApproveTicket(context.Background(), tk118New.ID, "approved second round"); err != nil {
			t.Fatalf("ApproveTicket(PR #118 newer): %v", err)
		}
		msg118 := waitBotInboxMessage(t, botMCP, "pr.triage.merged", 118, testGitHubToken)
		payload118, _ := msg118["payload"].(map[string]any)
		if payload118["ticket_id"] != tk118New.ID || payload118["auto_merged"] != false {
			t.Fatalf("unexpected merged receipt for newer ticket(PR #118): %#v", payload118)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 118)
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 118)
		if got := gh.mergeCalls(testRepo, 118); len(got) != 1 || got[0] != "sha-superseded-reject-118" {
			t.Fatalf("merge calls for PR #118 = %#v, want [sha-superseded-reject-118]", got)
		}

		// (c-2) Wait-event wakeup path when old ticket is superseded by a newer ticket for the same
		//       (repo, pr_number, head_sha): approving the old ticket wakes old github.pr.approval_merge,
		//       which MUST exit as superseded without calling GitHub GET/merge or emitting any receipt.
		gh.setPR(testRepo, 119, &mockPR{
			Number:  119,
			Title:   "feat(auth): superseded approved ticket never merges",
			HeadSHA: "sha-superseded-approve-119",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/superseded_approve.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})
		if _, err := adminAPI.Command(context.Background(), "github.pr.approval_merge", map[string]any{
			"repo":                 testRepo,
			"pr_number":            119,
			"head_sha":             "sha-superseded-approve-119",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("start old approval_merge(PR #119): %v", err)
		}
		tk119Old := waitPendingTicketForPR(t, workbenchAPI, 119)
		oldRunID119 := waitForEventWatchRunID(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk119Old.ID)

		// Start a second approval_merge creating a newer ticket for the same (repo, pr_number, head_sha).
		if _, err := adminAPI.Command(context.Background(), "github.pr.approval_merge", map[string]any{
			"repo":                 testRepo,
			"pr_number":            119,
			"head_sha":             "sha-superseded-approve-119",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("start newer approval_merge(PR #119): %v", err)
		}
		tk119New := waitPendingTicketForPRExcluding(t, workbenchAPI, 119, tk119Old.ID)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk119New.ID)

		// Approve the superseded old ticket: old approval_merge wakes from wait_event, detects tk119New,
		// and exits cleanly as superseded with zero GitHub calls and zero receipts.
		if _, err := workbenchAPI.ApproveTicket(context.Background(), tk119Old.ID, "late approve on superseded ticket"); err != nil {
			t.Fatalf("ApproveTicket(PR #119 old): %v", err)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk119Old.ID)
		waitForRunCompleted(t, cfg.Kernel.DBPath, oldRunID119)
		if got := gh.mergeCalls(testRepo, 119); len(got) != 0 {
			t.Fatalf("superseded ticket MUST NOT call GitHub merge API, got %#v", got)
		}
		if got := gh.prGetCount(testRepo, 119); got != 0 {
			t.Fatalf("superseded ticket MUST NOT call GitHub GET /pulls/119, got %d", got)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merged", 119)
		assertNoBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 119)

		// Cleanly reject the newer ticket so its workflow completes before shutdown.
		if _, err := workbenchAPI.RejectTicket(context.Background(), tk119New.ID, "reject newer ticket"); err != nil {
			t.Fatalf("RejectTicket(PR #119 newer): %v", err)
		}
		msg119Rej := waitBotInboxMessage(t, botMCP, "pr.triage.approval_rejected", 119, testGitHubToken)
		payload119Rej, _ := msg119Rej["payload"].(map[string]any)
		if payload119Rej["ticket_id"] != tk119New.ID {
			t.Fatalf("unexpected rejection receipt(PR #119): %#v", payload119Rej)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk119New.ID)
		if got := gh.mergeCalls(testRepo, 119); len(got) != 0 {
			t.Fatalf("PR #119 MUST NOT merge after rejecting newer ticket, got %#v", got)
		}
	})

	// --- Branch 5f: Concurrent merge TOCTOU recheck (PUT /merge 405/409 -> re-GET /pulls/{n}) ---
	t.Run("branch5f_concurrent_merge_405_recheck_no_false_failure", func(t *testing.T) {
		// (a) github.pr.poll low-risk auto-merge hits 405 "Pull Request is already merged",
		//     rechecks GET /pulls/121 -> merged=true with same head_sha -> returns already_merged
		//     without emitting pr.triage.merge_failed.
		gh.setPR(testRepo, 121, &mockPR{
			Number:                 121,
			Title:                  "docs: concurrent auto-merge already merged",
			HeadSHA:                "sha-race-low-121",
			ConcurrentMergeOnPut:   http.StatusMethodNotAllowed,
			ConcurrentMergeMessage: "Pull Request is already merged",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "docs/race.md", Additions: 3, Deletions: 1, Changes: 4},
			},
		})
		resp121, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            121,
			"head_sha":             "sha-race-low-121",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 50,
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("github.pr.poll(PR #121): %v", err)
		}
		var poll121 struct {
			Output map[string]any `json:"output"`
		}
		if err := resp121.Decode(&poll121); err != nil {
			t.Fatalf("decode poll output(PR #121): %v", err)
		}
		if poll121.Output["action"] != "already_merged" ||
			poll121.Output["merged"] != true ||
			poll121.Output["head_sha"] != "sha-race-low-121" ||
			poll121.Output["merge_sha"] != "merged-sha-race-low-121" {
			t.Fatalf("unexpected concurrent auto-merge output(PR #121): %#v", poll121.Output)
		}
		if got := gh.prGetCount(testRepo, 121); got != 2 {
			t.Fatalf("PR #121 GET count = %d, want 2 (initial GET + post-405 recheck GET)", got)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 121)

		// (b) github.pr.approval_merge hits 405 "Pull Request is already merged" after approval,
		//     rechecks GET /pulls/122 -> merged=true with same head_sha -> exits cleanly without
		//     emitting pr.triage.merge_failed.
		gh.setPR(testRepo, 122, &mockPR{
			Number:                 122,
			Title:                  "feat(auth): concurrent approval_merge already merged",
			HeadSHA:                "sha-race-approval-122",
			ConcurrentMergeOnPut:   http.StatusMethodNotAllowed,
			ConcurrentMergeMessage: "Pull Request is already merged",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/race_approval.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})
		if _, err := adminAPI.Command(context.Background(), "github.pr.approval_merge", map[string]any{
			"repo":                 testRepo,
			"pr_number":            122,
			"head_sha":             "sha-race-approval-122",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"approval_timeout":     "24h",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("start github.pr.approval_merge(PR #122): %v", err)
		}
		tk122 := waitPendingTicketForPR(t, workbenchAPI, 122)
		runID122 := waitForEventWatchRunID(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.decided", tk122.ID)
		if _, err := workbenchAPI.ApproveTicket(context.Background(), tk122.ID, "approve concurrent merge"); err != nil {
			t.Fatalf("ApproveTicket(PR #122): %v", err)
		}
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk122.ID)
		waitForRunCompleted(t, cfg.Kernel.DBPath, runID122)
		if got := gh.mergeCalls(testRepo, 122); len(got) != 1 || got[0] != "sha-race-approval-122" {
			t.Fatalf("merge calls for PR #122 = %#v, want [sha-race-approval-122]", got)
		}
		if got := gh.prGetCount(testRepo, 122); got != 2 {
			t.Fatalf("PR #122 GET count = %d, want 2 (pre-merge GET + post-405 recheck GET)", got)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 122)
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merged", 122)

		// (c) github.pr.poll approved-ticket direct merge hits 405 "Pull Request is already merged",
		//     rechecks GET /pulls/123 -> merged=true with same head_sha -> returns already_merged
		//     without emitting pr.triage.merge_failed.
		gh.setPR(testRepo, 123, &mockPR{
			Number:                 123,
			Title:                  "feat(auth): concurrent poll approved direct merge already merged",
			HeadSHA:                "sha-race-poll-approved-123",
			ConcurrentMergeOnPut:   http.StatusMethodNotAllowed,
			ConcurrentMergeMessage: "Pull Request is already merged",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "auth/race_poll_approved.go", Additions: 10, Deletions: 2, Changes: 12},
			},
		})
		if _, err := adminAPI.Command(context.Background(), "github.pr.approval_merge", map[string]any{
			"repo":                 testRepo,
			"pr_number":            123,
			"head_sha":             "sha-race-poll-approved-123",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"approval_timeout":     "150ms",
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		}); err != nil {
			t.Fatalf("start github.pr.approval_merge(PR #123): %v", err)
		}
		waitBotInboxMessage(t, botMCP, "pr.triage.approval_timeout", 123, testGitHubToken)
		waitForApprovalMergeCompleted(t, cfg.Kernel.DBPath, "sha-race-poll-approved-123")
		tk123 := waitPendingTicketForPR(t, workbenchAPI, 123)
		waitForEventWatchCleared(t, cfg.Kernel.WorkflowsDBPath, "ticket.decided", tk123.ID)
		if _, err := workbenchAPI.ApproveTicket(context.Background(), tk123.ID, "late approve before poll race"); err != nil {
			t.Fatalf("ApproveTicket(PR #123): %v", err)
		}
		resp123, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            123,
			"head_sha":             "sha-race-poll-approved-123",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 200,
			"sensitive_paths":      []string{"auth/"},
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("github.pr.poll(PR #123): %v", err)
		}
		var poll123 struct {
			Output map[string]any `json:"output"`
		}
		if err := resp123.Decode(&poll123); err != nil {
			t.Fatalf("decode poll output(PR #123): %v", err)
		}
		if poll123.Output["action"] != "already_merged" ||
			poll123.Output["merged"] != true ||
			poll123.Output["ticket_id"] != tk123.ID ||
			poll123.Output["merge_sha"] != "merged-sha-race-poll-approved-123" {
			t.Fatalf("unexpected concurrent approved-poll output(PR #123): %#v", poll123.Output)
		}
		if got := gh.prGetCount(testRepo, 123); got != 2 {
			t.Fatalf("PR #123 GET count = %d, want 2 (initial GET + post-405 recheck GET)", got)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 123)

		// (d) PUT /merge returns 409 and recheck GET sees merged=true with a different head.sha ->
		//     reports head_changed (merged_different_sha) rather than merge_failed.
		gh.setPR(testRepo, 124, &mockPR{
			Number:                  124,
			Title:                   "docs: concurrent merge with drifted sha",
			HeadSHA:                 "sha-race-locked-124",
			ConcurrentMergeOnPut:    http.StatusConflict,
			ConcurrentMergeMessage:  "Head branch was modified",
			ConcurrentMergedHeadSHA: "sha-race-other-124",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "docs/drift_race.md", Additions: 2, Deletions: 1, Changes: 3},
			},
		})
		resp124, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            124,
			"head_sha":             "sha-race-locked-124",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 50,
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("github.pr.poll(PR #124): %v", err)
		}
		var poll124 struct {
			Output map[string]any `json:"output"`
		}
		if err := resp124.Decode(&poll124); err != nil {
			t.Fatalf("decode poll output(PR #124): %v", err)
		}
		if poll124.Output["action"] != "head_changed" ||
			poll124.Output["reason"] != "head_changed" ||
			poll124.Output["current_head_sha"] != "sha-race-other-124" {
			t.Fatalf("unexpected head_changed recheck output(PR #124): %#v", poll124.Output)
		}
		diff124 := waitBotInboxMessage(t, botMCP, "pr.triage.merged_different_sha", 124, testGitHubToken)
		diff124Payload, _ := diff124["payload"].(map[string]any)
		if diff124Payload["reason"] != "head_changed" || diff124Payload["current_head_sha"] != "sha-race-other-124" {
			t.Fatalf("unexpected head_changed receipt(PR #124): %#v", diff124Payload)
		}
		assertNoBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 124)

		// (e) Genuine merge failure (405 + recheck GET confirms merged=false) still emits merge_failed.
		gh.setPR(testRepo, 125, &mockPR{
			Number:           125,
			Title:            "docs: genuine merge failure",
			HeadSHA:          "sha-real-fail-125",
			FailMergeStatus:  http.StatusMethodNotAllowed,
			FailMergeMessage: "Pull Request is not mergeable",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "green"}},
			},
			Files: []mockFile{
				{Filename: "docs/fail.md", Additions: 2, Deletions: 1, Changes: 3},
			},
		})
		resp125, err := adminAPI.Command(context.Background(), "github.pr.poll", map[string]any{
			"repo":                 testRepo,
			"pr_number":            125,
			"head_sha":             "sha-real-fail-125",
			"api_base_url":         gh.server.URL,
			"max_auto_merge_lines": 50,
			"notify_to":            "user:" + botUser.ID,
			"submitted_by":         botUser.ID,
			"manual":               true,
		})
		if err != nil {
			t.Fatalf("github.pr.poll(PR #125): %v", err)
		}
		var poll125 struct {
			Output map[string]any `json:"output"`
		}
		if err := resp125.Decode(&poll125); err != nil {
			t.Fatalf("decode poll output(PR #125): %v", err)
		}
		if poll125.Output["action"] != "merge_failed" {
			t.Fatalf("unexpected genuine merge_failed output(PR #125): %#v", poll125.Output)
		}
		if got := gh.prGetCount(testRepo, 125); got != 2 {
			t.Fatalf("PR #125 GET count = %d, want 2 (initial GET + post-405 recheck GET)", got)
		}
		fail125 := waitBotInboxMessage(t, botMCP, "pr.triage.merge_failed", 125, testGitHubToken)
		fail125Payload, _ := fail125["payload"].(map[string]any)
		if intOf(fail125Payload["http_status"]) != http.StatusMethodNotAllowed {
			t.Fatalf("unexpected genuine merge_failed receipt(PR #125): %#v", fail125Payload)
		}
	})
}

// --- Mock GitHub TLS Server ---

type mockCheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Summary    string `json:"-"`
}

type mockThreadComment struct {
	Author string
	Body   string
}

type mockReviewThread struct {
	ID         string
	IsResolved bool
	IsOutdated bool
	Path       string
	Line       int
	Comments   []mockThreadComment
}

type mockReview struct {
	ID     int    `json:"id"`
	Author string `json:"-"`
	State  string `json:"state"`
	Body   string `json:"body"`
}

type mockFile struct {
	Filename  string `json:"filename"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Changes   int    `json:"changes"`
}

type mockPR struct {
	Number                  int
	Title                   string
	HeadSHA                 string
	CheckHeadSHA            string
	State                   string
	Merged                  bool
	MergeCommitSHA          string
	FailPRGetRemaining      int
	ConcurrentMergeOnPut    int
	ConcurrentMergeMessage  string
	ConcurrentMergedHeadSHA string
	FailMergeStatus         int
	FailMergeMessage        string
	CheckPageSize           int
	ThreadPageSize          int
	CheckPolls              [][]mockCheckRun
	ReviewThreads           []mockReviewThread
	Reviews                 []mockReview
	Files                   []mockFile
}

type mockGitHub struct {
	t            *testing.T
	wantAuth     string
	server       *httptest.Server
	mu           sync.Mutex
	prs          map[string]*mockPR
	pollCounts   map[string]int
	prGets       map[string]int
	merges       map[string][]string
	graphqlPaths map[string][]string
}

func newMockGitHub(t *testing.T, token string) *mockGitHub {
	t.Helper()
	m := &mockGitHub{
		t:            t,
		wantAuth:     "Bearer " + token,
		prs:          map[string]*mockPR{},
		pollCounts:   map[string]int{},
		prGets:       map[string]int{},
		merges:       map[string][]string{},
		graphqlPaths: map[string][]string{},
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockGitHub) prKey(repo string, num int) string {
	return fmt.Sprintf("%s#%d", repo, num)
}

func (m *mockGitHub) setPR(repo string, num int, pr *mockPR) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prs[m.prKey(repo, num)] = pr
}

func (m *mockGitHub) updateHeadSHA(repo string, num int, sha string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pr, ok := m.prs[m.prKey(repo, num)]; ok {
		pr.HeadSHA = sha
	}
}

func (m *mockGitHub) mergeCalls(repo string, num int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.merges[m.prKey(repo, num)])
}

func (m *mockGitHub) checkPollCount(repo, sha string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pollCounts[repo+"@"+sha]
}

func (m *mockGitHub) prGetCount(repo string, num int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prGets[m.prKey(repo, num)]
}

func (m *mockGitHub) graphqlPathsFor(repo string, num int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.graphqlPaths[m.prKey(repo, num)])
}

func (m *mockGitHub) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != m.wantAuth {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"bad credentials"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if (r.URL.Path == "/graphql" || r.URL.Path == "/api/graphql") && r.Method == http.MethodPost {
		m.handleGraphQL(w, r)
		return
	}
	// Expected REST paths (both github.com and GitHub Enterprise /api/v3 prefix):
	// [/api/v3]/repos/{owner}/{repo}/commits/{sha}/check-runs
	// [/api/v3]/repos/{owner}/{repo}/pulls/{num}
	// [/api/v3]/repos/{owner}/{repo}/pulls/{num}/reviews
	// [/api/v3]/repos/{owner}/{repo}/pulls/{num}/files
	// [/api/v3]/repos/{owner}/{repo}/pulls/{num}/merge
	restPath := strings.TrimPrefix(r.URL.Path, "/api/v3")
	parts := strings.Split(strings.Trim(restPath, "/"), "/")
	if len(parts) < 5 || parts[0] != "repos" {
		http.NotFound(w, r)
		return
	}
	repo := parts[1] + "/" + parts[2]
	page, perPage := parsePagination(r, 100)

	if parts[3] == "commits" && len(parts) == 6 && parts[5] == "check-runs" && r.Method == http.MethodGet {
		sha := parts[4]
		m.mu.Lock()
		key := repo + "@" + sha
		var pollIdx int
		if page <= 1 {
			pollIdx = m.pollCounts[key]
			m.pollCounts[key] = pollIdx + 1
		} else {
			pollIdx = max(m.pollCounts[key]-1, 0)
		}
		var pr *mockPR
		for k, candidate := range m.prs {
			if strings.HasPrefix(k, repo+"#") && (candidate.HeadSHA == sha || candidate.CheckHeadSHA == sha) {
				pr = candidate
				break
			}
		}
		var allRuns []map[string]any
		pageSize := perPage
		if pr != nil && len(pr.CheckPolls) > 0 {
			if pr.CheckPageSize > 0 {
				pageSize = pr.CheckPageSize
			}
			idx := min(pollIdx, len(pr.CheckPolls)-1)
			for _, cr := range pr.CheckPolls[idx] {
				allRuns = append(allRuns, map[string]any{
					"name":        cr.Name,
					"status":      cr.Status,
					"conclusion":  cr.Conclusion,
					"details_url": m.server.URL + "/checks/" + cr.Name,
					"output":      map[string]any{"summary": cr.Summary},
				})
			}
		}
		m.mu.Unlock()
		pageRuns := slicePage(allRuns, page, pageSize)
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(allRuns), "check_runs": pageRuns})
		return
	}

	if parts[3] != "pulls" {
		http.NotFound(w, r)
		return
	}
	num, err := strconv.Atoi(parts[4])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m.mu.Lock()
	pr, ok := m.prs[m.prKey(repo, num)]
	if !ok {
		m.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	if len(parts) == 5 && r.Method == http.MethodGet {
		m.prGets[m.prKey(repo, num)]++
		if pr.FailPRGetRemaining > 0 {
			pr.FailPRGetRemaining--
			m.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "transient upstream error"})
			return
		}
		state := pr.State
		if state == "" {
			if pr.Merged {
				state = "closed"
			} else {
				state = "open"
			}
		}
		resp := map[string]any{
			"number":           pr.Number,
			"title":            pr.Title,
			"state":            state,
			"merged":           pr.Merged,
			"merge_commit_sha": pr.MergeCommitSHA,
			"html_url":         m.server.URL + "/" + repo + "/pull/" + strconv.Itoa(num),
			"head":             map[string]any{"sha": pr.HeadSHA},
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
		return
	}
	if len(parts) == 6 && parts[5] == "reviews" && r.Method == http.MethodGet {
		out := make([]map[string]any, 0, len(pr.Reviews))
		for _, rev := range pr.Reviews {
			out = append(out, map[string]any{
				"id":       rev.ID,
				"state":    rev.State,
				"body":     rev.Body,
				"user":     map[string]any{"login": rev.Author},
				"html_url": m.server.URL + "/reviews/" + strconv.Itoa(rev.ID),
			})
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(slicePage(out, page, perPage))
		return
	}
	if len(parts) == 6 && parts[5] == "files" && r.Method == http.MethodGet {
		files := slices.Clone(pr.Files)
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(slicePage(files, page, perPage))
		return
	}
	if len(parts) == 6 && parts[5] == "merge" && r.Method == http.MethodPut {
		var body struct {
			SHA         string `json:"sha"`
			MergeMethod string `json:"merge_method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.merges[m.prKey(repo, num)] = append(m.merges[m.prKey(repo, num)], body.SHA)
		if pr.ConcurrentMergeOnPut != 0 {
			status := pr.ConcurrentMergeOnPut
			msg := pr.ConcurrentMergeMessage
			if msg == "" {
				msg = "Pull Request is already merged"
			}
			pr.Merged = true
			pr.State = "closed"
			if pr.ConcurrentMergedHeadSHA != "" {
				pr.HeadSHA = pr.ConcurrentMergedHeadSHA
			}
			if pr.MergeCommitSHA == "" {
				pr.MergeCommitSHA = "merged-" + pr.HeadSHA
			}
			m.mu.Unlock()
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": false, "message": msg})
			return
		}
		if pr.FailMergeStatus != 0 {
			status := pr.FailMergeStatus
			msg := pr.FailMergeMessage
			if msg == "" {
				msg = "Pull Request is not mergeable"
			}
			m.mu.Unlock()
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": false, "message": msg})
			return
		}
		match := body.SHA == pr.HeadSHA
		if match {
			pr.Merged = true
			pr.State = "closed"
			pr.MergeCommitSHA = "merged-" + body.SHA
		}
		m.mu.Unlock()
		if !match {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": false, "message": "Head branch was modified"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": "merged-" + body.SHA, "message": "Pull Request successfully merged"})
		return
	}
	m.mu.Unlock()
	http.NotFound(w, r)
}

func (m *mockGitHub) handleGraphQL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"message": err.Error()}}})
		return
	}
	owner, _ := req.Variables["owner"].(string)
	name, _ := req.Variables["name"].(string)
	number := intOf(req.Variables["number"])
	cursor, _ := req.Variables["cursor"].(string)

	m.mu.Lock()
	prKey := m.prKey(owner+"/"+name, number)
	m.graphqlPaths[prKey] = append(m.graphqlPaths[prKey], r.URL.Path)
	pr, ok := m.prs[prKey]
	if !ok {
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"message": "pull request not found"}}})
		return
	}
	threads := slices.Clone(pr.ReviewThreads)
	pageSize := pr.ThreadPageSize
	if pageSize <= 0 {
		pageSize = 100
	}
	m.mu.Unlock()

	start := 0
	if strings.HasPrefix(cursor, "cursor:") {
		if n, err := strconv.Atoi(strings.TrimPrefix(cursor, "cursor:")); err == nil && n >= 0 {
			start = n
		}
	}
	if start > len(threads) {
		start = len(threads)
	}
	end := min(start+pageSize, len(threads))
	hasNext := end < len(threads)
	endCursor := ""
	if hasNext {
		endCursor = fmt.Sprintf("cursor:%d", end)
	}
	nodes := make([]map[string]any, 0, end-start)
	for _, th := range threads[start:end] {
		commentNodes := make([]map[string]any, 0, len(th.Comments))
		for _, c := range th.Comments {
			commentNodes = append(commentNodes, map[string]any{
				"author": map[string]any{"login": c.Author},
				"body":   c.Body,
			})
		}
		nodes = append(nodes, map[string]any{
			"id":         th.ID,
			"isResolved": th.IsResolved,
			"isOutdated": th.IsOutdated,
			"path":       th.Path,
			"line":       th.Line,
			"comments":   map[string]any{"nodes": commentNodes},
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviewThreads": map[string]any{
						"pageInfo": map[string]any{
							"hasNextPage": hasNext,
							"endCursor":   endCursor,
						},
						"nodes": nodes,
					},
				},
			},
		},
	})
}

func parsePagination(r *http.Request, defaultPerPage int) (int, int) {
	page := 1
	if v, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && v > 0 {
		page = v
	}
	perPage := defaultPerPage
	if v, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && v > 0 {
		perPage = v
	}
	return page, perPage
}

func slicePage[T any](items []T, page, perPage int) []T {
	if page <= 0 {
		page = 1
	}
	if perPage <= 0 {
		perPage = 100
	}
	start := (page - 1) * perPage
	if start >= len(items) {
		return []T{}
	}
	end := min(start+perPage, len(items))
	return items[start:end]
}

// --- Test Helpers (MCP, TUI, Polling) ---

type mcpTestClient struct {
	base    string
	token   string
	session string
	seq     int
}

func newMCPClient(t *testing.T, base, token string) *mcpTestClient {
	t.Helper()
	c := &mcpTestClient{base: base, token: token}
	status, body, sid := c.post(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      c.nextID(),
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-11-25"},
	})
	if status != http.StatusOK || sid == "" {
		t.Fatalf("MCP initialize failed: status=%d sid=%q body=%s", status, sid, body)
	}
	c.session = sid
	status, body, _ = c.post(t, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	if status != http.StatusAccepted {
		t.Fatalf("MCP notifications/initialized failed: status=%d body=%s", status, body)
	}
	return c
}

func (c *mcpTestClient) nextID() int {
	c.seq++
	return c.seq
}

func (c *mcpTestClient) post(t *testing.T, payload map[string]any) (int, string, string) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.base+"/mcp", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.session != "" {
		req.Header.Set("MCP-Session-Id", c.session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("MCP-Session-Id")
}

func (c *mcpTestClient) listTools(t *testing.T) string {
	t.Helper()
	status, body, _ := c.post(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      c.nextID(),
		"method":  "tools/list",
	})
	if status != http.StatusOK {
		t.Fatalf("MCP tools/list failed: %d %s", status, body)
	}
	return body
}

func (c *mcpTestClient) callTool(t *testing.T, toolName, pipeline string, inputs map[string]any) string {
	t.Helper()
	status, body, _ := c.post(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      c.nextID(),
		"method":  "tools/call",
		"params": map[string]any{
			"name": toolName,
			"arguments": map[string]any{
				"pipeline": pipeline,
				"inputs":   inputs,
			},
		},
	})
	if status != http.StatusOK {
		t.Fatalf("MCP tools/call %s(%s) HTTP %d: %s", toolName, pipeline, status, body)
	}
	var env struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode MCP response: %v (%s)", err, body)
	}
	if env.Error != nil {
		t.Fatalf("MCP RPC error for %s(%s): %s", toolName, pipeline, env.Error.Message)
	}
	if env.Result.IsError {
		t.Fatalf("MCP tool error for %s(%s): %s", toolName, pipeline, body)
	}
	if len(env.Result.Content) == 0 {
		return ""
	}
	return env.Result.Content[0].Text
}

func waitBotInboxMessage(t *testing.T, botMCP *mcpTestClient, wantKind string, wantPR int, secretToken string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var lastText string
	for time.Now().Before(deadline) {
		text := botMCP.callTool(t, "query", "notify.pull", map[string]any{})
		lastText = text
		if strings.Contains(text, secretToken) {
			t.Fatalf("GitHub secret token leaked into Bot inbox: %s", text)
		}
		var execRes struct {
			Output struct {
				Messages []map[string]any `json:"messages"`
			} `json:"output"`
		}
		if json.Unmarshal([]byte(text), &execRes) == nil {
			for _, m := range execRes.Output.Messages {
				kind, _ := m["kind"].(string)
				payload, _ := m["payload"].(map[string]any)
				if kind == wantKind && intOf(payload["pr_number"]) == wantPR {
					return m
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for Bot inbox kind=%q pr=%d; last=%s", wantKind, wantPR, lastText)
	return nil
}

func assertNoBotInboxMessage(t *testing.T, botMCP *mcpTestClient, forbiddenKind string, wantPR int) {
	t.Helper()
	text := botMCP.callTool(t, "query", "notify.pull", map[string]any{})
	var execRes struct {
		Output struct {
			Messages []map[string]any `json:"messages"`
		} `json:"output"`
	}
	if err := json.Unmarshal([]byte(text), &execRes); err != nil {
		t.Fatalf("decode notify.pull: %v (%s)", err, text)
	}
	for _, m := range execRes.Output.Messages {
		kind, _ := m["kind"].(string)
		payload, _ := m["payload"].(map[string]any)
		if kind == forbiddenKind && intOf(payload["pr_number"]) == wantPR {
			t.Fatalf("unexpected Bot inbox message kind=%q for PR #%d: %#v", forbiddenKind, wantPR, m)
		}
	}
}

func countTicketsForPR(t *testing.T, adminAPI *gateway.Client, repo string, prNum int, headSHA string) int {
	t.Helper()
	resp, err := adminAPI.Query(context.Background(), "ticket.list", map[string]any{})
	if err != nil {
		t.Fatalf("ticket.list: %v", err)
	}
	var out struct {
		Output struct {
			Tickets []tui.Ticket `json:"tickets"`
		} `json:"output"`
	}
	if err := resp.Decode(&out); err != nil {
		t.Fatalf("decode ticket.list: %v", err)
	}
	count := 0
	for _, tk := range out.Output.Tickets {
		if tk.Snapshot["repo"] == repo && intOf(tk.Snapshot["pr_number"]) == prNum && tk.Snapshot["head_sha"] == headSHA {
			count++
		}
	}
	return count
}

func forceTicketStatusInDB(t *testing.T, ticketDBPath, ticketID, status, decidedBy, decisionNote string) {
	t.Helper()
	db, err := sql.Open("sqlite", ticketDBPath)
	if err != nil {
		t.Fatalf("open ticket db: %v", err)
	}
	defer func() { _ = db.Close() }()
	res, err := db.Exec(`UPDATE tickets SET status = ?, decided_by = ?, decision_note = ? WHERE id = ?`, status, decidedBy, decisionNote, ticketID)
	if err != nil {
		t.Fatalf("update ticket %s status to %s: %v", ticketID, status, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("expected 1 ticket updated for %s, got %d", ticketID, n)
	}
}

func waitPendingTicketForPR(t *testing.T, wb *tui.HTTPWorkbenchClient, wantPR int) tui.Ticket {
	t.Helper()
	return waitPendingTicketForPRExcluding(t, wb, wantPR, "")
}

func waitPendingTicketForPRExcluding(t *testing.T, wb *tui.HTTPWorkbenchClient, wantPR int, excludeID string) tui.Ticket {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last []tui.Ticket
	for time.Now().Before(deadline) {
		tickets, err := wb.ListPendingTickets(context.Background())
		if err == nil {
			last = tickets
			for _, tk := range tickets {
				if intOf(tk.Snapshot["pr_number"]) == wantPR && tk.ID != excludeID {
					return tk
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending ticket for PR #%d (exclude=%q); last=%+v", wantPR, excludeID, last)
	return tui.Ticket{}
}

func waitForEventWatch(t *testing.T, wfDBPath, runsDBPath, eventName, matchKey string) {
	t.Helper()
	_ = waitForEventWatchRunID(t, wfDBPath, runsDBPath, eventName, matchKey)
}

func waitForEventWatchRunID(t *testing.T, wfDBPath, runsDBPath, eventName, matchKey string) string {
	t.Helper()
	wfDB, err := sql.Open("sqlite", wfDBPath)
	if err != nil {
		t.Fatalf("open workflows db: %v", err)
	}
	defer func() { _ = wfDB.Close() }()
	runsDB, err := sql.Open("sqlite", runsDBPath)
	if err != nil {
		t.Fatalf("open runs db: %v", err)
	}
	defer func() { _ = runsDB.Close() }()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var runID string
		if err := wfDB.QueryRow(`SELECT run_id FROM event_watches WHERE event_name = ? AND match_key = ? LIMIT 1`, eventName, matchKey).Scan(&runID); err == nil && runID != "" {
			return runID
		}
		var failedPipe, errMsg string
		if err := runsDB.QueryRow(`SELECT pipeline_name, error FROM runs WHERE pipeline_name = 'github.pr.approval_merge' AND status = 'failed' LIMIT 1`).Scan(&failedPipe, &errMsg); err == nil {
			t.Fatalf("async pipeline %q failed before wait_event: %s", failedPipe, errMsg)
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for event_watches (%s, %s)", eventName, matchKey)
	return ""
}

func waitForEventWatchCleared(t *testing.T, wfDBPath, eventName, matchKey string) {
	t.Helper()
	wfDB, err := sql.Open("sqlite", wfDBPath)
	if err != nil {
		t.Fatalf("open workflows db: %v", err)
	}
	defer func() { _ = wfDB.Close() }()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var count int
		if err := wfDB.QueryRow(`SELECT COUNT(*) FROM event_watches WHERE event_name = ? AND match_key = ?`, eventName, matchKey).Scan(&count); err == nil && count == 0 {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for event_watches (%s, %s) to clear", eventName, matchKey)
}

func assertApprovalMergeActor(t *testing.T, runsDBPath, headSHA, wantActor string) {
	t.Helper()
	runsDB, err := sql.Open("sqlite", runsDBPath)
	if err != nil {
		t.Fatalf("open runs db: %v", err)
	}
	defer func() { _ = runsDB.Close() }()
	var actor string
	if err := runsDB.QueryRow(`SELECT actor_id FROM runs WHERE pipeline_name = 'github.pr.approval_merge' AND inputs LIKE ? ORDER BY created_at DESC LIMIT 1`, "%"+headSHA+"%").Scan(&actor); err != nil {
		t.Fatalf("approval_merge actor for %s: %v", headSHA, err)
	}
	if actor != wantActor {
		t.Fatalf("approval_merge actor for %s = %q, want admin %q", headSHA, actor, wantActor)
	}
}

func waitForApprovalMergeCompleted(t *testing.T, runsDBPath, headSHA string) {
	t.Helper()
	runsDB, err := sql.Open("sqlite", runsDBPath)
	if err != nil {
		t.Fatalf("open runs db: %v", err)
	}
	defer func() { _ = runsDB.Close() }()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var status string
		err := runsDB.QueryRow(`SELECT status FROM runs WHERE pipeline_name = 'github.pr.approval_merge' AND inputs LIKE ? ORDER BY created_at DESC LIMIT 1`, "%"+headSHA+"%").Scan(&status)
		if err == nil && status == "completed" {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for github.pr.approval_merge (%s) to reach status=completed", headSHA)
}

func waitForRunCompleted(t *testing.T, runsDBPath, runID string) {
	t.Helper()
	runsDB, err := sql.Open("sqlite", runsDBPath)
	if err != nil {
		t.Fatalf("open runs db: %v", err)
	}
	defer func() { _ = runsDB.Close() }()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var status, errMsg string
		err := runsDB.QueryRow(`SELECT status, error FROM runs WHERE id = ?`, runID).Scan(&status, &errMsg)
		if err == nil {
			if status == "failed" {
				t.Fatalf("run %s failed: %s", runID, errMsg)
			}
			if status == "completed" {
				return
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for run %s to reach status=completed", runID)
}

func waitAdminInboxMessage(t *testing.T, wb *tui.HTTPWorkbenchClient, wantKind string, wantPR int) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		items, err := wb.ListInbox(context.Background())
		if err == nil {
			for _, item := range items {
				if item.Kind == wantKind && intOf(item.Payload["pr_number"]) == wantPR {
					if wantKind == "pr.triage.approval_required" {
						assertApprovalActions(t, item)
					}
					return
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for admin inbox kind=%q pr=%d", wantKind, wantPR)
}

func assertApprovalActions(t *testing.T, item daemon.InboxItem) {
	t.Helper()
	ticketID, _ := item.Payload["ticket_id"].(string)
	if ticketID == "" {
		t.Fatalf("approval_required payload missing ticket_id: %#v", item.Payload)
	}
	if len(item.Actions) != 2 {
		t.Fatalf("approval_required actions = %#v, want 通过/拒绝", item.Actions)
	}
	want := []daemon.InboxAction{
		{Label: "通过", Pipeline: "ticket.approve", Params: map[string]any{"id": ticketID}},
		{Label: "拒绝", Pipeline: "ticket.reject", Params: map[string]any{"id": ticketID}},
	}
	for i, action := range want {
		got := item.Actions[i]
		if got.Label != action.Label || got.Pipeline != action.Pipeline {
			t.Fatalf("approval_required actions[%d] = %#v, want %#v", i, got, action)
		}
		id, _ := got.Params["id"].(string)
		if id != ticketID {
			t.Fatalf("approval_required actions[%d] ticket id = %q, want %q", i, id, ticketID)
		}
	}
}

func runTeaCmds(t *testing.T, model tui.WorkbenchModel, cmd tea.Cmd) tui.WorkbenchModel {
	t.Helper()
	if cmd == nil {
		return model
	}
	msg := cmd()
	if msg == nil {
		return model
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			model = runTeaCmds(t, model, sub)
		}
		return model
	}
	next, nextCmd := model.Update(msg)
	model = next.(tui.WorkbenchModel)
	if nextCmd != nil {
		model = runTeaCmds(t, model, nextCmd)
	}
	return model
}

func issuePairingCode(t *testing.T, pm *opsapi.PairManager) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/pair", strings.NewReader(`{}`))
	pm.HandleControlIssue(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleControlIssue = %d %s", rec.Code, rec.Body.String())
	}
	var out commonopsapi.PairIssueResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode pair response: %v", err)
	}
	return out.Code
}

func pickFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func waitHealthz(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("server %s /healthz timeout", base)
}

func intOf(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}
