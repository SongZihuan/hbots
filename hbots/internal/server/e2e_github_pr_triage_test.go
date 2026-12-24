package server_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
	"github.com/SongZihuan/hbots/hbots/internal/client/ops"
	"github.com/SongZihuan/hbots/hbots/internal/client/tui"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
	"github.com/SongZihuan/hbots/hbots/internal/server/host"
)

func templateRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "templates", "github-pr-triage"))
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
	if err := host.Init(home); err != nil {
		t.Fatalf("host.Init: %v", err)
	}
	if err := host.Validate(home, ""); err != nil {
		t.Fatalf("host.Validate(templates/github-pr-triage): %v", err)
	}
}

// TestE2EGitHubPRTriageThreeEnds boots a real hbots server (Execution HTTP + /mcp + Ops HTTP),
// hot-pushes templates/github-pr-triage/ via Ops API, injects a mock GitHub TLS server + sealed token,
// and exercises all three triage branches plus the post-approval head_sha drift guard.
func TestE2EGitHubPRTriageThreeEnds(t *testing.T) {
	const testGitHubToken = "ghp_e2e_mock_secret_token_never_leak"
	const testRepo = "acme/demo-service"

	gh := newMockGitHub(t, testGitHubToken)
	ghHost := mustHost(t, gh.server.URL)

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
  secrets:
    secret.github_token:
      hosts:
        - %q
      path_prefixes:
        - /repos
server:
  http:
    addr: %q
    ops_addr: %q
    shutdown_timeout: 2s
`, ghHost, execAddr, opsAddr)
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(cfgPath)
	if err != nil {
		t.Fatalf("app.Load: %v", err)
	}
	cfg.HTTP.Transport = gh.server.Client().Transport

	pm := gateway.NewPairManager()
	srvCtx, srvCancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() { srvDone <- gateway.ServeApp(srvCtx, cfg, pm) }()
	t.Cleanup(func() {
		srvCancel()
		select {
		case err := <-srvDone:
			if err != nil {
				t.Errorf("ServeApp: %v", err)
			}
		case <-time.After(8 * time.Second):
			t.Error("ServeApp did not exit on shutdown")
		}
	})

	waitHealthz(t, execBase)

	// 1. Ops pairing: issue one-time pairing code and redeem via Ops HTTP client.
	pairCode := issuePairingCode(t, pm)
	anonOps, err := ops.New(opsBase, "", 10*time.Second)
	if err != nil {
		t.Fatalf("ops.New: %v", err)
	}
	paired, err := anonOps.Pair(context.Background(), pairCode, "ops-admin")
	if err != nil {
		t.Fatalf("ops.Pair: %v", err)
	}
	adminToken := paired.Token
	opsClient, err := ops.New(opsBase, adminToken, 10*time.Second)
	if err != nil {
		t.Fatalf("ops.New(admin): %v", err)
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

	// 5. Initialize Bot MCP session and verify role-scoped tool visibility.
	botMCP := newMCPClient(t, execBase, botToken)
	toolsBody := botMCP.listTools(t)
	for _, want := range []string{"github.pr.submit", "notify.pull", "auth.me"} {
		if !strings.Contains(toolsBody, want) {
			t.Fatalf("bot MCP tools/list missing %q: %s", want, toolsBody)
		}
	}
	for _, forbidden := range []string{"github.pr.poll", "github.pr.approval_merge", "ticket.approve", "ticket.list"} {
		if strings.Contains(toolsBody, forbidden) {
			t.Fatalf("bot MCP tools/list leaked privileged pipeline %q: %s", forbidden, toolsBody)
		}
	}

	// Prepare human TUI workbench client using admin token against Execution HTTP.
	adminAPI := httpapi.New(httpapi.Config{
		BaseURL: execBase,
		Token:   adminToken,
		Timeout: 10 * time.Second,
	})
	workbenchAPI := &tui.HTTPWorkbenchClient{
		API:      adminAPI,
		Token:    adminToken,
		NotifyTo: "role:admin",
	}

	// --- Branch 1: Checks fail & unresolved review comments -> bundled return to Bot ---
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
			Comments: []mockComment{
				{ID: 11, Path: "parser.go", Line: 42, Author: "reviewer-a", Body: "Please handle empty input", Resolved: false},
				{ID: 12, Path: "parser.go", Line: 10, Author: "reviewer-a", Body: "Already fixed", Resolved: true},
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

	// --- Branch 2: Low-risk small change all green -> automatic Merge & receipt ---
	t.Run("branch2_low_risk_auto_merge", func(t *testing.T) {
		gh.setPR(testRepo, 102, &mockPR{
			Number:  102,
			Title:   "docs: update quickstart",
			HeadSHA: "sha-low-102",
			CheckPolls: [][]mockCheckRun{
				{{Name: "ci", Status: "queued", Conclusion: ""}},
				{{Name: "ci", Status: "completed", Conclusion: "success", Summary: "all green"}},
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

		// Wait until pending approval ticket exists and async workflow has parked on ticket.approved.
		ticket := waitPendingTicketForPR(t, workbenchAPI, 103)
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.approved", ticket.ID)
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
		waitForEventWatch(t, cfg.Kernel.WorkflowsDBPath, cfg.Kernel.DBPath, "ticket.approved", ticket.ID)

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
}

// --- Mock GitHub TLS Server ---

type mockCheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Summary    string `json:"-"`
}

type mockComment struct {
	ID       int    `json:"id"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Author   string `json:"-"`
	Body     string `json:"body"`
	Resolved bool   `json:"resolved"`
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
	Number     int
	Title      string
	HeadSHA    string
	CheckPolls [][]mockCheckRun
	Comments   []mockComment
	Reviews    []mockReview
	Files      []mockFile
}

type mockGitHub struct {
	t           *testing.T
	wantAuth    string
	server      *httptest.Server
	mu          sync.Mutex
	prs         map[string]*mockPR
	pollCounts  map[string]int
	prGets      map[string]int
	merges      map[string][]string
}

func newMockGitHub(t *testing.T, token string) *mockGitHub {
	t.Helper()
	m := &mockGitHub{
		t:          t,
		wantAuth:   "Bearer " + token,
		prs:        map[string]*mockPR{},
		pollCounts: map[string]int{},
		prGets:     map[string]int{},
		merges:     map[string][]string{},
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

func (m *mockGitHub) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != m.wantAuth {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"bad credentials"}`)
		return
	}
	// Expected paths:
	// /repos/{owner}/{repo}/commits/{sha}/check-runs
	// /repos/{owner}/{repo}/pulls/{num}
	// /repos/{owner}/{repo}/pulls/{num}/comments
	// /repos/{owner}/{repo}/pulls/{num}/reviews
	// /repos/{owner}/{repo}/pulls/{num}/files
	// /repos/{owner}/{repo}/pulls/{num}/merge
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 5 || parts[0] != "repos" {
		http.NotFound(w, r)
		return
	}
	repo := parts[1] + "/" + parts[2]
	w.Header().Set("Content-Type", "application/json")

	if parts[3] == "commits" && len(parts) == 6 && parts[5] == "check-runs" && r.Method == http.MethodGet {
		sha := parts[4]
		m.mu.Lock()
		key := repo + "@" + sha
		idx := m.pollCounts[key]
		m.pollCounts[key] = idx + 1
		var pr *mockPR
		for k, candidate := range m.prs {
			if strings.HasPrefix(k, repo+"#") && candidate.HeadSHA == sha {
				pr = candidate
				break
			}
		}
		var runs []map[string]any
		if pr != nil && len(pr.CheckPolls) > 0 {
			pollIdx := min(idx, len(pr.CheckPolls)-1)
			for _, cr := range pr.CheckPolls[pollIdx] {
				runs = append(runs, map[string]any{
					"name":        cr.Name,
					"status":      cr.Status,
					"conclusion":  cr.Conclusion,
					"details_url": m.server.URL + "/checks/" + cr.Name,
					"output":      map[string]any{"summary": cr.Summary},
				})
			}
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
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
		resp := map[string]any{
			"number":   pr.Number,
			"title":    pr.Title,
			"html_url": m.server.URL + "/" + repo + "/pull/" + strconv.Itoa(num),
			"head":     map[string]any{"sha": pr.HeadSHA},
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
		return
	}
	if len(parts) == 6 && parts[5] == "comments" && r.Method == http.MethodGet {
		out := make([]map[string]any, 0, len(pr.Comments))
		for _, c := range pr.Comments {
			out = append(out, map[string]any{
				"id":       c.ID,
				"path":     c.Path,
				"line":     c.Line,
				"body":     c.Body,
				"resolved": c.Resolved,
				"user":     map[string]any{"login": c.Author},
				"html_url": m.server.URL + "/comments/" + strconv.Itoa(c.ID),
			})
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(out)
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
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if len(parts) == 6 && parts[5] == "files" && r.Method == http.MethodGet {
		files := slices.Clone(pr.Files)
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(files)
		return
	}
	if len(parts) == 6 && parts[5] == "merge" && r.Method == http.MethodPut {
		var body struct {
			SHA         string `json:"sha"`
			MergeMethod string `json:"merge_method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.merges[m.prKey(repo, num)] = append(m.merges[m.prKey(repo, num)], body.SHA)
		match := body.SHA == pr.HeadSHA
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

func waitPendingTicketForPR(t *testing.T, wb *tui.HTTPWorkbenchClient, wantPR int) tui.Ticket {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last []tui.Ticket
	for time.Now().Before(deadline) {
		tickets, err := wb.ListPendingTickets(context.Background())
		if err == nil {
			last = tickets
			for _, tk := range tickets {
				if intOf(tk.Snapshot["pr_number"]) == wantPR {
					return tk
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending ticket for PR #%d; last=%+v", wantPR, last)
	return tui.Ticket{}
}

func waitForEventWatch(t *testing.T, wfDBPath, runsDBPath, eventName, matchKey string) {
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
		var count int
		if err := wfDB.QueryRow(`SELECT COUNT(*) FROM event_watches WHERE event_name = ? AND match_key = ?`, eventName, matchKey).Scan(&count); err == nil && count > 0 {
			return
		}
		var failedPipe, errMsg string
		if err := runsDB.QueryRow(`SELECT pipeline_name, error FROM runs WHERE status = 'failed' LIMIT 1`).Scan(&failedPipe, &errMsg); err == nil {
			t.Fatalf("async pipeline %q failed before wait_event: %s", failedPipe, errMsg)
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for event_watches (%s, %s)", eventName, matchKey)
}

func waitAdminInboxMessage(t *testing.T, wb *tui.HTTPWorkbenchClient, wantKind string, wantPR int) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		items, err := wb.ListInbox(context.Background())
		if err == nil {
			for _, item := range items {
				if item.Kind == wantKind && intOf(item.Payload["pr_number"]) == wantPR {
					return
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for admin inbox kind=%q pr=%d", wantKind, wantPR)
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

func issuePairingCode(t *testing.T, pm *gateway.PairManager) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/pair", strings.NewReader(`{}`))
	pm.HandleControlIssue(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleControlIssue = %d %s", rec.Code, rec.Body.String())
	}
	var out gateway.PairIssueResponse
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

func mustHost(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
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
