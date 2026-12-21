package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/hbots/internal/clientcfg"
	"github.com/SongZihuan/hbots/hbots/internal/gateway"
)

const (
	e2eRepoOwner     = "acme"
	e2eRepoName      = "app"
	e2ePRNumber      = 12
	e2eHeadSHA       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	e2eOtherSHA      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	e2eGitHubToken   = "ghp_e2e_release_loop_token_do_not_leak"
	e2ePollInterval  = "25ms"
	e2ePollTimeout   = "8s"
	e2eWaitTimeout   = 5 * time.Second
	e2ePendingWindow = 200 * time.Millisecond
	e2eBindAttempts  = 5
)

var (
	hbotsBin   string
	botgateBin string
)

func TestMain(m *testing.M) {
	code := 1
	defer func() { os.Exit(code) }()

	tmp, err := os.MkdirTemp("", "hbots-pr-release-e2e-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdir temp: %v\n", err)
		return
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	hbotsRoot := hbotsModuleRoot()
	repoRoot := filepath.Dir(hbotsRoot)
	hbotsBin = filepath.Join(tmp, "hbots")
	botgateBin = filepath.Join(tmp, "botgate")
	if err := buildModuleBin(hbotsRoot, "./cmd/hbots", hbotsBin); err != nil {
		fmt.Fprintf(os.Stderr, "build hbots: %v\n", err)
		return
	}
	if err := buildModuleBin(filepath.Join(repoRoot, "botgate"), "./cmd/botgate", botgateBin); err != nil {
		fmt.Fprintf(os.Stderr, "build botgate: %v\n", err)
		return
	}
	code = m.Run()
}

func TestPRReleaseSilentMergeLoop(t *testing.T) {
	h := bootReleaseLoop(t, &mockGitHub{
		sha: e2eHeadSHA, state: "open", mergeable: true, mergeState: "clean",
		checkStatus: "in_progress", conclusion: "",
	})

	out := h.botgateClientCommand(t, "github.release", map[string]any{"pr_number": e2ePRNumber, "owner": "evil", "name": "other"})
	flowID, _ := out["flow_id"].(string)
	if flowID == "" || out["status"] != "polling" {
		t.Fatalf("release receipt: %#v", out)
	}

	h.assertQuietDuring(t, e2ePendingWindow)

	h.gh.setChecks("completed", "success")
	ticket := h.waitHumanTicket(t, flowID)
	assertAntiSpoofTicket(t, ticket, flowID)

	if msgs := h.botInbox(t); len(msgs) != 0 {
		t.Fatalf("green checks must not notify bot: %#v", msgs)
	}

	settled, err := h.human.Approve(context.Background(), flowID, "lgtm")
	if err != nil {
		t.Fatalf("approve: %v\n%s", err, h.gateLog.String())
	}
	if settled.Status != "executed" {
		t.Fatalf("approve settle: %+v", settled)
	}
	if h.gh.mergeHits.Load() != 1 {
		t.Fatalf("expected silent merge, hits=%d", h.gh.mergeHits.Load())
	}
	if got := h.gh.lastMergeSHA(); got != e2eHeadSHA {
		t.Fatalf("merge sha=%q, want locked %q", got, e2eHeadSHA)
	}
	if msgs := h.botInbox(t); len(msgs) != 0 {
		t.Fatalf("successful merge must stay silent, bot inbox=%#v", msgs)
	}
}

func TestPRReleaseChecksFailedNotifiesBotOnly(t *testing.T) {
	h := bootReleaseLoop(t, &mockGitHub{
		sha: e2eHeadSHA, state: "open", mergeable: true, mergeState: "clean",
		checkStatus: "completed", conclusion: "failure",
	})

	out := h.botCommand(t, "github.release", map[string]any{"pr_number": e2ePRNumber})
	flowID, _ := out["flow_id"].(string)
	payload := h.waitBotFailure(t, flowID, "checks_failed")
	if payload["repo"] != e2eRepoOwner+"/"+e2eRepoName || payload["head_sha"] != e2eHeadSHA {
		t.Fatalf("bot failure identity: %#v", payload)
	}
	if tickets := h.humanTickets(t); len(tickets) != 0 {
		t.Fatalf("failed checks must not bother approver: %+v", tickets)
	}
	if h.gh.mergeHits.Load() != 0 {
		t.Fatal("failed checks must not merge")
	}
}

func TestPRReleaseHumanRejectNotifiesBot(t *testing.T) {
	h := bootReleaseLoop(t, &mockGitHub{
		sha: e2eHeadSHA, state: "open", mergeable: true, mergeState: "clean",
		checkStatus: "completed", conclusion: "success",
	})

	out := h.botCommand(t, "github.release", map[string]any{"pr_number": e2ePRNumber})
	flowID, _ := out["flow_id"].(string)
	_ = h.waitHumanTicket(t, flowID)

	rejected, err := h.human.Reject(context.Background(), flowID, "needs more tests")
	if err != nil {
		t.Fatalf("reject: %v\n%s", err, h.gateLog.String())
	}
	if rejected.Status != "rejected" {
		t.Fatalf("reject: %+v", rejected)
	}
	payload := h.waitBotFailure(t, flowID, "human_rejected")
	if payload["details"] != "needs more tests" {
		t.Fatalf("reject payload: %#v", payload)
	}
	if h.gh.mergeHits.Load() != 0 {
		t.Fatal("reject must not merge")
	}
}

func TestPRReleaseApproveSHAChangedNotifiesBot(t *testing.T) {
	h := bootReleaseLoop(t, &mockGitHub{
		sha: e2eHeadSHA, state: "open", mergeable: true, mergeState: "clean",
		checkStatus: "completed", conclusion: "success",
	})

	out := h.botCommand(t, "github.release", map[string]any{"pr_number": e2ePRNumber})
	flowID, _ := out["flow_id"].(string)
	_ = h.waitHumanTicket(t, flowID)

	h.gh.setSHA(e2eOtherSHA)
	settled, err := h.human.Approve(context.Background(), flowID, "lgtm")
	if err != nil {
		t.Fatalf("approve after sha drift: %v\n%s", err, h.gateLog.String())
	}
	if settled.Status != "failed" || settled.Reason != "sha_changed" {
		t.Fatalf("sha change settle: %+v", settled)
	}
	_ = h.waitBotFailure(t, flowID, "sha_changed")
	if h.gh.mergeHits.Load() != 0 {
		t.Fatal("sha change must not merge")
	}
}

func TestPRReleaseApproveMergeConflictNotifiesBot(t *testing.T) {
	h := bootReleaseLoop(t, &mockGitHub{
		sha: e2eHeadSHA, state: "open", mergeable: true, mergeState: "clean",
		checkStatus: "completed", conclusion: "success",
	})

	out := h.botCommand(t, "github.release", map[string]any{"pr_number": e2ePRNumber})
	flowID, _ := out["flow_id"].(string)
	_ = h.waitHumanTicket(t, flowID)

	h.gh.setMergeable(false, "dirty")
	settled, err := h.human.Approve(context.Background(), flowID, "lgtm")
	if err != nil {
		t.Fatalf("approve after conflict: %v\n%s", err, h.gateLog.String())
	}
	if settled.Status != "failed" || settled.Reason != "merge_conflict" {
		t.Fatalf("conflict settle: %+v", settled)
	}
	_ = h.waitBotFailure(t, flowID, "merge_conflict")
	if h.gh.mergeHits.Load() != 0 {
		t.Fatal("conflict must not merge")
	}
}

type harness struct {
	gh         *mockGitHub
	human      *gateway.Client
	bot        *httpapi.Client
	botToken   string
	gateLog    *syncBuffer
	cfgPath    string
	gatewayURL string
}

func bootReleaseLoop(t *testing.T, initial *mockGitHub) *harness {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	cfgPath := filepath.Join(root, ".hbots", "config.yaml")

	gh := initial.clone()
	ghSrv := httptest.NewServer(gh.handler())
	t.Cleanup(ghSrv.Close)

	initOut := runHbotsInit(t, workspace, cfgPath, "http://127.0.0.1:1")
	assertInitArtifacts(t, workspace, cfgPath, initOut)

	h := &harness{
		gh:      gh,
		cfgPath: cfgPath,
		gateLog: new(syncBuffer),
	}
	var lastErr error
	for attempt := 1; attempt <= e2eBindAttempts; attempt++ {
		gatewayURL := "http://" + freeAddr(t)
		rewriteClientGateway(t, cfgPath, gatewayURL)
		patchWorkspaceForTest(t, workspace, gatewayURL, ghSrv.URL)
		proc := startBotgate(t, workspace, h.gateLog)
		if err := waitHealthz(gatewayURL, proc, h.gateLog); err != nil {
			lastErr = err
			proc.stop()
			continue
		}
		h.gatewayURL = gatewayURL
		t.Cleanup(proc.stop)
		break
	}
	if h.gatewayURL == "" {
		t.Fatalf("botgate failed to bind after %d attempts: %v\n%s", e2eBindAttempts, lastErr, h.gateLog.String())
	}

	human, err := gateway.Open(cfgPath, h.gatewayURL)
	if err != nil {
		t.Fatalf("open human gateway client: %v", err)
	}
	h.human = human
	h.botToken = parseBotToken(t, initOut)
	h.bot = httpapi.New(httpapi.Config{BaseURL: h.gatewayURL, Token: h.botToken, Timeout: 30 * time.Second})
	if err := h.human.Healthz(context.Background()); err != nil {
		t.Fatalf("human healthz: %v\n%s", err, h.gateLog.String())
	}
	return h
}

func runHbotsInit(t *testing.T, workspace, cfgPath, gatewayURL string) string {
	t.Helper()
	cmd := exec.Command(hbotsBin, "init",
		"--repo", e2eRepoOwner+"/"+e2eRepoName,
		"--workspace", workspace,
		"--config", cfgPath,
		"--url", gatewayURL,
	)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hbots init: %v\n%s", err, out)
	}
	return string(out)
}

func assertInitArtifacts(t *testing.T, workspace, cfgPath, initOut string) {
	t.Helper()
	for _, name := range []string{"github.release.star", "githubflow.pr.star", "githubflow.lock.star", "githubflow.ci.star"} {
		raw, err := os.ReadFile(filepath.Join(workspace, "pipelines", name))
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		if !strings.Contains(src, `owner = "`+e2eRepoOwner+`"`) || !strings.Contains(src, `name = "`+e2eRepoName+`"`) {
			t.Fatalf("%s was not pinned:\n%s", name, src)
		}
	}
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("human config perm = %o, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "GITHUB_TOKEN") || strings.Contains(string(raw), e2eGitHubToken) {
		t.Fatalf("human config leaked GitHub secret:\n%s", raw)
	}
	saved, err := clientcfg.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.AccessToken == "" {
		t.Fatalf("saved client config = %+v", saved)
	}
	if strings.Contains(initOut, saved.AccessToken) {
		t.Fatal("init stdout reprinted approver token")
	}
	botToken := parseBotToken(t, initOut)
	if botToken == "" || botToken == saved.AccessToken {
		t.Fatal("init must issue distinct bot and approver tokens")
	}
}

func rewriteClientGateway(t *testing.T, cfgPath, gatewayURL string) {
	t.Helper()
	saved, err := clientcfg.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	saved.GatewayURL = gatewayURL
	if err := clientcfg.Save(cfgPath, saved); err != nil {
		t.Fatal(err)
	}
}

func patchWorkspaceForTest(t *testing.T, workspace, gatewayURL, githubURL string) {
	t.Helper()
	cfgPath := filepath.Join(workspace, "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	server, _ := doc["server"].(map[string]any)
	if server == nil {
		server = map[string]any{}
		doc["server"] = server
	}
	httpCfg, _ := server["http"].(map[string]any)
	if httpCfg == nil {
		httpCfg = map[string]any{}
		server["http"] = httpCfg
	}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(gatewayURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	httpCfg["addr"] = "127.0.0.1:" + port

	plugins, _ := doc["plugins"].(map[string]any)
	gh, _ := plugins["githubflow"].(map[string]any)
	if gh == nil {
		t.Fatal("workspace missing githubflow plugin")
	}
	ghCfg, _ := gh["config"].(map[string]any)
	if ghCfg == nil {
		ghCfg = map[string]any{}
		gh["config"] = ghCfg
	}
	ghCfg["api_base_url"] = githubURL
	ghCfg["poll_interval"] = e2ePollInterval
	ghCfg["poll_timeout"] = e2ePollTimeout

	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

type botgateProc struct {
	cancel context.CancelFunc
	cmd    *exec.Cmd
	done   chan struct{}
}

func startBotgate(t *testing.T, workspace string, logBuf *syncBuffer) *botgateProc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, botgateBin, "serve", "-c", workspace)
	cmd.Env = append(os.Environ(), "GITHUB_TOKEN="+e2eGitHubToken, "GOWORK=off")
	cmd.Stdout = logBuf
	cmd.Stderr = logBuf
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start botgate: %v", err)
	}
	proc := &botgateProc{cancel: cancel, cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(proc.done)
	}()
	return proc
}

func (p *botgateProc) stop() {
	if p == nil {
		return
	}
	p.cancel()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func (p *botgateProc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func waitHealthz(gatewayURL string, proc *botgateProc, logBuf *syncBuffer) error {
	deadline := time.Now().Add(e2eWaitTimeout)
	client := &http.Client{Timeout: 200 * time.Millisecond}
	for time.Now().Before(deadline) {
		if proc.exited() {
			return fmt.Errorf("botgate exited before healthz\n%s", logBuf.String())
		}
		resp, err := client.Get(gatewayURL + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("botgate healthz timeout\n%s", logBuf.String())
}

func (h *harness) botgateClientCommand(t *testing.T, pipeline string, inputs map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(botgateBin, "client", "command", pipeline, "--url", h.gatewayURL, "--token", h.botToken, "--input", string(raw))
	cmd.Env = append(os.Environ(), "GOWORK=off", "BOTGATE_TOKEN="+h.botToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("botgate client command %s: %v\n%s\n%s", pipeline, err, out, h.gateLog.String())
	}
	var res gate.ExecuteResult
	if err := json.Unmarshal(bytes.TrimSpace(out), &res); err != nil {
		t.Fatalf("decode client command %s: %v\n%s", pipeline, err, out)
	}
	if res.Output == nil {
		return map[string]any{}
	}
	return res.Output
}

func (h *harness) botCommand(t *testing.T, pipeline string, inputs map[string]any) map[string]any {
	t.Helper()
	resp, err := h.bot.Command(context.Background(), pipeline, inputs)
	if err != nil {
		body := ""
		if resp != nil {
			body = string(resp.Body)
		}
		t.Fatalf("%s: %v %s\n%s", pipeline, err, body, h.gateLog.String())
	}
	var res gate.ExecuteResult
	if err := resp.Decode(&res); err != nil {
		t.Fatalf("decode %s: %v body=%s", pipeline, err, resp.Body)
	}
	if res.Output == nil {
		return map[string]any{}
	}
	return res.Output
}

func (h *harness) botInbox(t *testing.T) []map[string]any {
	t.Helper()
	resp, err := h.bot.Query(context.Background(), "notify.pull", map[string]any{"limit": 50})
	if err != nil {
		body := ""
		if resp != nil {
			body = string(resp.Body)
		}
		t.Fatalf("bot notify.pull: %v %s\n%s", err, body, h.gateLog.String())
	}
	var res gate.ExecuteResult
	if err := resp.Decode(&res); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res.Output["messages"])
	var msgs []map[string]any
	_ = json.Unmarshal(raw, &msgs)
	return msgs
}

func (h *harness) humanTickets(t *testing.T) []gateway.Ticket {
	t.Helper()
	tickets, err := h.human.PullTickets(context.Background())
	if err != nil {
		t.Fatalf("human PullInbox: %v\n%s", err, h.gateLog.String())
	}
	return tickets
}

func (h *harness) assertQuietDuring(t *testing.T, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		if tickets := h.humanTickets(t); len(tickets) != 0 {
			t.Fatalf("pending checks must not bother human: %+v", tickets)
		}
		if msgs := h.botInbox(t); len(msgs) != 0 {
			t.Fatalf("pending checks must not notify bot: %#v", msgs)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (h *harness) waitHumanTicket(t *testing.T, flowID string) gateway.Ticket {
	t.Helper()
	deadline := time.Now().Add(e2eWaitTimeout)
	for time.Now().Before(deadline) {
		for _, ticket := range h.humanTickets(t) {
			if ticket.FlowID == flowID {
				return ticket
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for human ticket %s\n%s", flowID, h.gateLog.String())
	return gateway.Ticket{}
}

func (h *harness) waitBotFailure(t *testing.T, flowID, reason string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(e2eWaitTimeout)
	for time.Now().Before(deadline) {
		for _, msg := range h.botInbox(t) {
			if msg["kind"] != "pr_release_failed" {
				continue
			}
			payload, _ := msg["payload"].(map[string]any)
			if payload["flow_id"] == flowID && payload["reason"] == reason {
				return payload
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for bot %s on %s\n%s", reason, flowID, h.gateLog.String())
	return nil
}

func assertAntiSpoofTicket(t *testing.T, ticket gateway.Ticket, flowID string) {
	t.Helper()
	if ticket.FlowID != flowID || ticket.Repo != e2eRepoOwner+"/"+e2eRepoName || ticket.PRNumber != e2ePRNumber {
		t.Fatalf("ticket identity: %+v", ticket)
	}
	if ticket.Title != "ship it" || ticket.HTMLURL == "" || ticket.LockedHeadSHA != e2eHeadSHA {
		t.Fatalf("anti-spoof ticket: %+v", ticket)
	}
	if ticket.ChangedFiles != 3 || ticket.Additions != 10 || ticket.Deletions != 2 {
		t.Fatalf("ticket diff stats: %+v", ticket)
	}
	if ticket.MergeMethod != "squash" || ticket.Status != "pending" || !strings.Contains(ticket.ChecksSummary, "passed") {
		t.Fatalf("ticket checks/method: %+v", ticket)
	}
}

func parseBotToken(t *testing.T, initOut string) string {
	t.Helper()
	lines := strings.Split(initOut, "\n")
	for i, line := range lines {
		if strings.Contains(line, "Bot Token") && i+1 < len(lines) {
			token := strings.TrimSpace(lines[i+1])
			if token != "" {
				return token
			}
		}
	}
	t.Fatalf("init output missing bot token:\n%s", initOut)
	return ""
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func hbotsModuleRoot() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(file))
}

func buildModuleBin(dir, pkg, out string) error {
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w\n%s", err, raw)
	}
	return nil
}

type mockGitHub struct {
	mu          sync.Mutex
	sha         string
	state       string
	draft       bool
	mergeable   bool
	mergeState  string
	checkStatus string
	conclusion  string
	mergeHits   atomic.Int32
	mergeSHA    atomic.Value
}

func (m *mockGitHub) clone() *mockGitHub {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &mockGitHub{
		sha: m.sha, state: m.state, draft: m.draft, mergeable: m.mergeable,
		mergeState: m.mergeState, checkStatus: m.checkStatus, conclusion: m.conclusion,
	}
}

func (m *mockGitHub) snapshot() (sha, state, mergeState, checkStatus, conclusion string, draft, mergeable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sha, m.state, m.mergeState, m.checkStatus, m.conclusion, m.draft, m.mergeable
}

func (m *mockGitHub) setChecks(status, conclusion string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checkStatus, m.conclusion = status, conclusion
}

func (m *mockGitHub) setSHA(sha string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sha = sha
}

func (m *mockGitHub) setMergeable(mergeable bool, mergeState string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mergeable, m.mergeState = mergeable, mergeState
}

func (m *mockGitHub) lastMergeSHA() string {
	v, _ := m.mergeSHA.Load().(string)
	return v
}

func (m *mockGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner") != e2eRepoOwner || r.PathValue("repo") != e2eRepoName {
			http.NotFound(w, r)
			return
		}
		sha, state, mergeState, _, _, draft, mergeable := m.snapshot()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": e2ePRNumber, "state": state, "draft": draft, "merged": false, "title": "ship it",
			"html_url": "https://github.com/acme/app/pull/12", "changed_files": 3, "additions": 10, "deletions": 2,
			"mergeable": mergeable, "mergeable_state": mergeState,
			"head": map[string]any{"sha": sha, "ref": "feat"}, "base": map[string]any{"ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner") != e2eRepoOwner || r.PathValue("repo") != e2eRepoName {
			http.NotFound(w, r)
			return
		}
		_, _, _, status, conclusion, _, _ := m.snapshot()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"check_runs":  []map[string]any{{"name": "ci", "status": status, "conclusion": conclusion, "html_url": "https://github.com/acme/app/runs/1"}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner") != e2eRepoOwner || r.PathValue("repo") != e2eRepoName {
			http.NotFound(w, r)
			return
		}
		_, _, _, status, conclusion, _, _ := m.snapshot()
		combined := "success"
		if status != "completed" {
			combined = "pending"
		} else if conclusion != "success" {
			combined = "failure"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": combined, "sha": r.PathValue("sha"), "total_count": 1,
			"statuses": []map[string]any{{"context": "legacy", "state": combined}},
		})
	})
	mux.HandleFunc("PUT /repos/{owner}/{repo}/pulls/{number}/merge", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner") != e2eRepoOwner || r.PathValue("repo") != e2eRepoName {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sha, _ := body["sha"].(string)
		m.mergeSHA.Store(sha)
		m.mergeHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": sha, "message": "ok"})
	})
	return mux
}
