package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/tui"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
)

func stubClientTUI(t *testing.T, tty bool, runFn func(context.Context, tui.WorkbenchOptions) error) *int {
	t.Helper()
	origTTY, origRun := isTTY, runClientTUI
	calls := 0
	isTTY = func() bool { return tty }
	runClientTUI = func(ctx context.Context, opts tui.WorkbenchOptions) error {
		calls++
		if runFn != nil {
			return runFn(ctx, opts)
		}
		return nil
	}
	t.Cleanup(func() {
		isTTY = origTTY
		runClientTUI = origRun
	})
	return &calls
}

func stubTerminals(t *testing.T, stdinTTY, stdoutTTY bool) {
	t.Helper()
	orig := isTerminal
	isTerminal = func(fd uintptr) bool {
		switch fd {
		case os.Stdin.Fd():
			return stdinTTY
		case os.Stdout.Fd():
			return stdoutTTY
		default:
			return orig(fd)
		}
	}
	t.Cleanup(func() { isTerminal = orig })
}

func TestBareHbotsQuickEntryBranches(t *testing.T) {
	t.Run("TTY + logged in via config opens TUI", func(t *testing.T) {
		clearClientEnv(t)
		cfgPath := filepath.Join(t.TempDir(), ".hbots", "config.yaml")
		if err := config.SaveClient(cfgPath, "http://127.0.0.1:9090", testClientToken); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HBOTS_CONFIG", cfgPath)

		var gotOpts tui.WorkbenchOptions
		calls := stubClientTUI(t, true, func(_ context.Context, opts tui.WorkbenchOptions) error {
			gotOpts = opts
			return nil
		})
		out, err := execute(t)
		mustExitCode(t, err, ExitOK)
		if *calls != 1 {
			t.Fatalf("runClientTUI calls = %d, want 1 (out=%q)", *calls, out)
		}
		if gotOpts.ServerURL != "http://127.0.0.1:9090" || gotOpts.API == nil || gotOpts.Daemon == nil {
			t.Fatalf("unexpected workbench opts: %+v", gotOpts)
		}
		if strings.Contains(out, "Usage:") {
			t.Fatalf("should not print help when opening TUI:\n%s", out)
		}
	})

	t.Run("TTY + logged in via env opens TUI", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("HBOTS_URL", "https://gate.example.com")
		t.Setenv("HBOTS_TOKEN", testClientToken)

		var gotURL string
		calls := stubClientTUI(t, true, func(_ context.Context, opts tui.WorkbenchOptions) error {
			gotURL = opts.ServerURL
			return nil
		})
		_, err := execute(t)
		mustExitCode(t, err, ExitOK)
		if *calls != 1 || gotURL != "https://gate.example.com" {
			t.Fatalf("calls=%d url=%q", *calls, gotURL)
		}
	})

	t.Run("TTY + not logged in prints help and exits 0", func(t *testing.T) {
		clearClientEnv(t)
		calls := stubClientTUI(t, true, nil)

		out, err := execute(t)
		mustExitCode(t, err, ExitOK)
		if *calls != 0 {
			t.Fatalf("should not open TUI when not logged in, calls=%d", *calls)
		}
		if !strings.Contains(out, "Usage:") || !strings.Contains(out, "hbots") {
			t.Fatalf("expected help output:\n%s", out)
		}
	})

	t.Run("Non-TTY + logged in prints help and exits 0", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("HBOTS_URL", "http://127.0.0.1:8080")
		t.Setenv("HBOTS_TOKEN", testClientToken)
		calls := stubClientTUI(t, false, nil)

		out, err := execute(t)
		mustExitCode(t, err, ExitOK)
		if *calls != 0 {
			t.Fatalf("should not open TUI in non-TTY, calls=%d", *calls)
		}
		if !strings.Contains(out, "Usage:") {
			t.Fatalf("expected help output:\n%s", out)
		}
	})

	t.Run("Half-TTY (stdin or stdout non-TTY) + logged in prints help and exits 0", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("HBOTS_URL", "http://127.0.0.1:8080")
		t.Setenv("HBOTS_TOKEN", testClientToken)

		origRun := runClientTUI
		calls := 0
		runClientTUI = func(context.Context, tui.WorkbenchOptions) error { calls++; return nil }
		t.Cleanup(func() { runClientTUI = origRun })

		for _, tc := range []struct{ in, out bool }{{false, true}, {true, false}} {
			stubTerminals(t, tc.in, tc.out)
			out, err := execute(t)
			mustExitCode(t, err, ExitOK)
			if calls != 0 || !strings.Contains(out, "Usage:") {
				t.Fatalf("in=%v out=%v: calls=%d out=%s", tc.in, tc.out, calls, out)
			}
		}
	})

	t.Run("TTY + valid config without token prints help and exits 0", func(t *testing.T) {
		clearClientEnv(t)
		cfgDir := filepath.Join(t.TempDir(), ".hbots")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "client.yaml")
		if err := os.WriteFile(cfgPath, []byte("gateway_url: http://127.0.0.1:8080\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HBOTS_CONFIG", cfgPath)
		calls := stubClientTUI(t, true, nil)

		out, err := execute(t)
		mustExitCode(t, err, ExitOK)
		if *calls != 0 || !strings.Contains(out, "Usage:") {
			t.Fatalf("expected help exit 0 when logged out, calls=%d out=%s", *calls, out)
		}
	})

	t.Run("TTY + corrupted YAML config returns ExitUsage instead of help", func(t *testing.T) {
		clearClientEnv(t)
		cfgDir := filepath.Join(t.TempDir(), ".hbots")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "client.yaml")
		if err := os.WriteFile(cfgPath, []byte("gateway_url: [broken\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HBOTS_CONFIG", cfgPath)
		calls := stubClientTUI(t, true, nil)

		out, err := execute(t)
		mustExitCode(t, err, ExitUsage)
		if *calls != 0 {
			t.Fatalf("should not open TUI on broken config, calls=%d", *calls)
		}
		if strings.Contains(out, "Usage:") {
			t.Fatalf("should not swallow config error into help:\n%s", out)
		}
		if !strings.Contains(err.Error(), "读取客户端配置失败") {
			t.Fatalf("unexpected error message: %v", err)
		}
	})

	t.Run("TTY + overly open config permissions returns ExitUsage instead of help", func(t *testing.T) {
		clearClientEnv(t)
		cfgDir := filepath.Join(t.TempDir(), ".hbots")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "client.yaml")
		if err := os.WriteFile(cfgPath, []byte("gateway_url: http://127.0.0.1:8080\naccess_token: "+testClientToken+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HBOTS_CONFIG", cfgPath)
		calls := stubClientTUI(t, true, nil)

		out, err := execute(t)
		mustExitCode(t, err, ExitUsage)
		if *calls != 0 || strings.Contains(out, "Usage:") || !strings.Contains(err.Error(), "0600") {
			t.Fatalf("expected 0600 ExitUsage error: err=%v calls=%d out=%s", err, *calls, out)
		}
	})

	t.Run("TTY + invalid server URL returns ExitUsage instead of help", func(t *testing.T) {
		for _, tok := range []string{"", testClientToken} {
			clearClientEnv(t)
			t.Setenv("HBOTS_URL", "ftp://invalid.example.com")
			t.Setenv("HBOTS_TOKEN", tok)
			calls := stubClientTUI(t, true, nil)

			out, err := execute(t)
			mustExitCode(t, err, ExitUsage)
			if *calls != 0 || strings.Contains(out, "Usage:") || !strings.Contains(err.Error(), "无效的服务端地址") {
				t.Fatalf("tok=%q: expected invalid URL ExitUsage error, err=%v calls=%d out=%s", tok, err, *calls, out)
			}
		}
	})

	t.Run("TTY + logged in still honors --help and --version and rejects unknown cmd", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("HBOTS_URL", "http://127.0.0.1:8080")
		t.Setenv("HBOTS_TOKEN", testClientToken)
		calls := stubClientTUI(t, true, nil)

		out, err := execute(t, "--help")
		mustExitCode(t, err, ExitOK)
		if !strings.Contains(out, "Usage:") || *calls != 0 {
			t.Fatalf("--help failed: calls=%d out=%s", *calls, out)
		}

		out, err = execute(t, "--version")
		mustExitCode(t, err, ExitOK)
		if !strings.Contains(out, version) || *calls != 0 {
			t.Fatalf("--version failed: calls=%d out=%s", *calls, out)
		}

		if _, err := execute(t, "no-such-cmd"); err == nil || *calls != 0 {
			t.Fatalf("unknown cmd should error without opening TUI: err=%v calls=%d", err, *calls)
		}
	})
}

func TestClientTUICmdValidationAndAuth(t *testing.T) {
	clearClientEnv(t)

	// --help works in non-TTY without login.
	out, err := execute(t, "client", "tui", "--help")
	mustExitCode(t, err, ExitOK)
	for _, want := range []string{"tui", "--socket", "--state-file", "--pipeline", "--to", "--interval"} {
		if !strings.Contains(out, want) {
			t.Fatalf("client tui --help missing %q:\n%s", want, out)
		}
	}

	// Non-TTY returns ExitUsage with clear Chinese message.
	calls := stubClientTUI(t, false, nil)
	_, err = execute(t, "client", "tui")
	mustExitCode(t, err, ExitUsage)
	if !strings.Contains(err.Error(), "交互式终端") || *calls != 0 {
		t.Fatalf("unexpected non-TTY err=%v calls=%d", err, *calls)
	}

	// Non-TTY with --json emits structured JSON envelope.
	out, err = execute(t, "client", "tui", "--json")
	mustExitCode(t, err, ExitUsage)
	env := decodeEnvelope(t, out)
	if env.OK || env.Command != "tui" || env.ExitCode != ExitUsage || env.Error == nil || env.Error.Code != "non_interactive" {
		t.Fatalf("unexpected non-TTY JSON envelope: %+v", env)
	}

	// TTY + not logged in returns ExitAuth.
	calls = stubClientTUI(t, true, nil)
	_, err = execute(t, "client", "tui")
	mustExitCode(t, err, ExitAuth)
	if !strings.Contains(err.Error(), "未登录") || *calls != 0 {
		t.Fatalf("unexpected unauth err=%v calls=%d", err, *calls)
	}

	// Extra positional argument returns ExitUsage.
	_, err = execute(t, "client", "tui", "extra")
	mustExitCode(t, err, ExitUsage)

	// Invalid --interval returns ExitUsage.
	_, err = execute(t, "client", "tui", "--interval", "0s")
	mustExitCode(t, err, ExitUsage)

	// TTY + logged in launches TUI.
	var gotURL string
	calls = stubClientTUI(t, true, func(_ context.Context, opts tui.WorkbenchOptions) error {
		gotURL = opts.ServerURL
		return nil
	})
	_, err = execute(t, "client", "tui", "--url", "http://127.0.0.1:8181", "--token", testClientToken)
	mustExitCode(t, err, ExitOK)
	if *calls != 1 || gotURL != "http://127.0.0.1:8181" {
		t.Fatalf("calls=%d url=%q", *calls, gotURL)
	}
}

func TestClientTUIEndToEndWithRealServerTicketsAndNotify(t *testing.T) {
	clearClientEnv(t)
	srv := startRemoteOpsServer(t, true)

	// Pair admin and push real ticket + notify pipelines.
	opsCfgPath := filepath.Join(t.TempDir(), ".hbots", "ops.yaml")
	clientCfgPath := filepath.Join(t.TempDir(), ".hbots", "client.yaml")
	pairResp, err := srv.pair.Issue(commonopsapi.PairIssueRequest{})
	if err != nil {
		t.Fatalf("pair.Issue: %v", err)
	}
	if out, err := execute(t, "ops", "pair", "--config", opsCfgPath, "--ops-url", srv.opsBase, "--name", "rootadmin", pairResp.Code); err != nil {
		t.Fatalf("ops pair: %v\n%s", err, out)
	}

	pipelines := map[string]string{
		"ticket.create": `pipeline(name = "ticket.create", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.ticket.create(approver_role = inputs["approver_role"], summary = inputs["summary"], snapshot = inputs.get("snapshot"))
`,
		"ticket.list": `pipeline(name = "ticket.list", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.ticket.list(status = inputs.get("status", ""))
`,
		"ticket.get": `pipeline(name = "ticket.get", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.ticket.get(id = inputs["id"])
`,
		"ticket.approve": `pipeline(name = "ticket.approve", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.ticket.approve(id = inputs["id"], note = inputs.get("note", ""))
`,
		"ticket.reject": `pipeline(name = "ticket.reject", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.ticket.reject(id = inputs["id"], note = inputs.get("note", ""))
`,
		"notify.send": `pipeline(name = "notify.send", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.notify.send(to = inputs["to"], kind = inputs.get("kind", "notice"), payload = inputs.get("payload"))
`,
		"notify.pull": `pipeline(name = "notify.pull", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.notify.pull()
`,
	}
	for name, src := range pipelines {
		if out, err := executeIn(t, src, "ops", "pipeline", "push", "--config", opsCfgPath, "--name", name); err != nil {
			t.Fatalf("push %s: %v\n%s", name, err, out)
		}
	}

	// Create approver user alice and login via `hbots client login`.
	createdOut, err := execute(t, "ops", "auth", "user", "create", "--config", opsCfgPath, "--name", "alice", "--role", "approver")
	if err != nil {
		t.Fatalf("create alice: %v\n%s", err, createdOut)
	}
	aliceID := fieldValue(t, createdOut, "id=")
	tokOut, err := execute(t, "ops", "auth", "user", "issue-token", "--config", opsCfgPath, aliceID)
	if err != nil {
		t.Fatalf("issue token: %v\n%s", err, tokOut)
	}
	aliceToken := extractPlainToken(t, tokOut)
	if out, err := executeIn(t, aliceToken+"\n", "client", "login", "--config", clientCfgPath, "--url", srv.execBase); err != nil {
		t.Fatalf("client login: %v\n%s", err, out)
	}

	// Create 2 pending tickets and 1 notification on the real server.
	tk1 := createTicketViaCLI(t, clientCfgPath, `{"approver_role":"approver","summary":"发布生产版本","snapshot":{"version":"v2.0.0"}}`)
	tk2 := createTicketViaCLI(t, clientCfgPath, `{"approver_role":"approver","summary":"扩容数据库","snapshot":{"replicas":3}}`)
	notifyInput, _ := json.Marshal(map[string]any{"to": "user:" + aliceID, "kind": "approval", "payload": map[string]any{"title": "新工单待审", "body": "请尽快审批"}})
	if out, err := execute(t, "client", "cmd", "notify.send", "--config", clientCfgPath, "--input", string(notifyInput)); err != nil {
		t.Fatalf("notify.send: %v\n%s", err, out)
	}

	// Drive real WorkbenchModel through bare `hbots` quick entry (TTY + logged in)!
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HBOTS_CONFIG", clientCfgPath)
	stubClientTUI(t, true, func(ctx context.Context, opts tui.WorkbenchOptions) error {
		opts.PollInterval = 0
		m := tui.NewWorkbench(ctx, opts)
		m = driveCmd(t, m, m.Init())

		view := m.View()
		for _, want := range []string{"[待审工单 (2)]", "通知收件箱 (1)", tk1, tk2, "发布生产版本", "v2.0.0"} {
			if !strings.Contains(view, want) {
				t.Fatalf("initial real-server view missing %q:\n%s", want, view)
			}
		}

		// Switch to inbox and verify real notification.
		m = driveKey(t, m, tea.KeyTab)
		if !strings.Contains(m.View(), "新工单待审") || !strings.Contains(m.View(), "请尽快审批") {
			t.Fatalf("real inbox view missing message:\n%s", m.View())
		}
		m = driveKey(t, m, tea.KeyTab)

		// Fetch detail via Enter (real ticket.get), then approve first ticket (a -> y).
		m = driveKey(t, m, tea.KeyEnter)
		m = driveKey(t, m, tea.KeyRunes, 'a')
		m = driveKey(t, m, tea.KeyRunes, 'y')
		if !strings.Contains(m.View(), "已批准工单 "+tk1+" → approved") || !strings.Contains(m.View(), "[待审工单 (1)]") {
			t.Fatalf("approve view unexpected:\n%s", m.View())
		}

		// Reject second ticket with reason (x -> reason -> Enter).
		m = driveKey(t, m, tea.KeyRunes, 'x')
		for _, r := range "缺少压测报告" {
			m = driveKey(t, m, tea.KeyRunes, r)
		}
		m = driveKey(t, m, tea.KeyEnter)
		if !strings.Contains(m.View(), "已驳回工单 "+tk2+" → rejected") || !strings.Contains(m.View(), "暂无待审工单") {
			t.Fatalf("reject view unexpected:\n%s", m.View())
		}
		return nil
	})
	if _, err := execute(t); err != nil {
		t.Fatalf("bare hbots E2E failed: %v", err)
	}

	// Verify real server ticket state changed for both tickets!
	if st1 := queryTicketStatusViaCLI(t, clientCfgPath, tk1); st1 != "approved" {
		t.Fatalf("server ticket %s status = %q, want approved", tk1, st1)
	}
	if st2 := queryTicketStatusViaCLI(t, clientCfgPath, tk2); st2 != "rejected" {
		t.Fatalf("server ticket %s status = %q, want rejected", tk2, st2)
	}
}

func createTicketViaCLI(t *testing.T, cfgPath, input string) string {
	t.Helper()
	out, err := execute(t, "client", "cmd", "ticket.create", "--config", cfgPath, "--input", input, "--json")
	mustExitCode(t, err, ExitOK)
	env := decodeEnvelope(t, out)
	var data struct {
		Output struct {
			ID string `json:"id"`
		} `json:"output"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil || data.Output.ID == "" {
		t.Fatalf("decode created ticket: %v (%s)", err, out)
	}
	return data.Output.ID
}

func queryTicketStatusViaCLI(t *testing.T, cfgPath, id string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"id": id})
	out, err := execute(t, "client", "query", "ticket.get", "--config", cfgPath, "--input", string(raw), "--json")
	mustExitCode(t, err, ExitOK)
	env := decodeEnvelope(t, out)
	var data struct {
		Output struct {
			Status string `json:"status"`
		} `json:"output"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode ticket.get: %v (%s)", err, out)
	}
	return data.Output.Status
}

func driveKey(t *testing.T, m tui.WorkbenchModel, typ tea.KeyType, runes ...rune) tui.WorkbenchModel {
	t.Helper()
	msg := tea.KeyMsg{Type: typ}
	if typ == tea.KeyRunes {
		msg.Runes = runes
	}
	next, cmd := m.Update(msg)
	return driveCmd(t, next.(tui.WorkbenchModel), cmd)
}

func driveCmd(t *testing.T, m tui.WorkbenchModel, cmd tea.Cmd) tui.WorkbenchModel {
	t.Helper()
	for cmd != nil {
		done := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { done <- c() }(cmd)
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("TUI E2E command timed out")
		}
		if msg == nil {
			return m
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				m = driveCmd(t, m, c)
			}
			return m
		}
		next, nextCmd := m.Update(msg)
		m = next.(tui.WorkbenchModel)
		cmd = nextCmd
	}
	return m
}
