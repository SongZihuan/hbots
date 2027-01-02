package tui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
)

func TestWorkbenchLoadNavigateSwitchTabsAndDetail(t *testing.T) {
	api := &fakeWorkbenchAPI{
		tickets: []Ticket{
			{ID: "tk-1", Status: "pending", ApproverRole: "approver", Summary: "发布 v1.2", Snapshot: map[string]any{"repo": "acme/app", "sha": "abc123"}},
			{ID: "tk-2", Status: "pending", ApproverRole: "approver", Summary: "变更配置", Snapshot: map[string]any{"env": "prod"}},
		},
		detailByID: map[string]Ticket{
			"tk-2": {ID: "tk-2", Status: "pending", ApproverRole: "approver", Summary: "变更配置（已刷新）", Snapshot: map[string]any{"env": "prod", "diff": "+5/-1"}},
		},
		inbox: []daemon.InboxItem{
			{Seq: 1, Kind: "approval", To: "user:u1", Payload: map[string]any{"title": "新待审工单", "body": "请审批 tk-1"}, Read: false},
			{Seq: 2, Kind: "notice", To: "user:u1", Payload: map[string]any{"title": "部署通知", "body": "构建完成"}, Read: true},
		},
	}
	dc := &fakeDaemonControl{status: daemon.ServiceStatus{OK: true, State: "running", PID: 4242, Cursor: 7, LastPollAt: time.Date(2026, 12, 24, 10, 30, 0, 0, time.UTC)}}

	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{
		ServerURL: "http://127.0.0.1:8080", API: api, Daemon: dc,
	}))

	view := m.View()
	for _, want := range []string{"HBots 审批工作台", "Daemon: 运行中 | PID 4242 | 游标 7", "[待审工单 (2)]", "通知收件箱 (2)", "tk-1", "发布 v1.2", "工单详情", "abc123"} {
		if !strings.Contains(view, want) {
			t.Fatalf("initial view missing %q:\n%s", want, view)
		}
	}

	// Move down to tk-2 with 'j', press Enter to fetch authoritative detail via ticket.get.
	m = wbKey(t, m, tea.KeyRunes, 'j')
	m = wbKey(t, m, tea.KeyEnter)
	if api.gotID != "tk-2" {
		t.Fatalf("GetTicket id = %q, want tk-2", api.gotID)
	}
	for _, want := range []string{"变更配置（已刷新）", "diff: +5/-1"} {
		if !strings.Contains(m.View(), want) {
			t.Fatalf("detail view missing %q:\n%s", want, m.View())
		}
	}

	// Switch to inbox tab via Tab, navigate down with down arrow.
	m = wbKey(t, m, tea.KeyTab)
	for _, want := range []string{"[通知收件箱 (2)]", "新待审工单", "通知详情", "请审批 tk-1", "未读"} {
		if !strings.Contains(m.View(), want) {
			t.Fatalf("inbox view missing %q:\n%s", want, m.View())
		}
	}
	m = wbKey(t, m, tea.KeyDown)
	if !strings.Contains(m.View(), "构建完成") || !strings.Contains(m.View(), "已读") {
		t.Fatalf("second inbox item detail missing:\n%s", m.View())
	}

	// Switch back with '1' and move up with 'k'.
	m = wbKey(t, m, tea.KeyRunes, '1')
	m = wbKey(t, m, tea.KeyRunes, 'k')
	if !strings.Contains(m.View(), "abc123") {
		t.Fatalf("expected back on tk-1:\n%s", m.View())
	}
}

func TestWorkbenchApproveConfirmCancelAndRefresh(t *testing.T) {
	api := &fakeWorkbenchAPI{
		tickets: []Ticket{{ID: "tk-1", Status: "pending", ApproverRole: "approver", Summary: "发布"}},
	}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{ServerURL: "http://127.0.0.1:8080", API: api}))

	// Press 'a' -> confirmation prompt, Esc cancels.
	m = wbKey(t, m, tea.KeyRunes, 'a')
	if !strings.Contains(m.View(), "确认批准工单 tk-1") || api.approvedID != "" {
		t.Fatalf("expected confirmation without approving:\n%s", m.View())
	}
	m = wbKey(t, m, tea.KeyEsc)
	if strings.Contains(m.View(), "确认批准") || api.approvedID != "" {
		t.Fatalf("cancel should dismiss confirmation:\n%s", m.View())
	}

	// Press 'a' then 'y' -> approves and refreshes list.
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyRunes, 'y')
	if api.approvedID != "tk-1" {
		t.Fatalf("approvedID = %q, want tk-1", api.approvedID)
	}
	view := m.View()
	if !strings.Contains(view, "已批准工单 tk-1 → approved") || !strings.Contains(view, "暂无待审工单") {
		t.Fatalf("unexpected view after approve:\n%s", view)
	}
}

func TestWorkbenchRejectWithReasonAndRefresh(t *testing.T) {
	api := &fakeWorkbenchAPI{
		tickets: []Ticket{{ID: "tk-9", Status: "pending", ApproverRole: "approver", Summary: "高风险变更"}},
	}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{ServerURL: "http://127.0.0.1:8080", API: api}))

	// Open reject prompt, type text with space + backspace + Chinese, cancel with Esc.
	m = wbKey(t, m, tea.KeyRunes, 'x')
	if !strings.Contains(m.View(), "驳回工单 tk-9 原因") {
		t.Fatalf("expected reject prompt:\n%s", m.View())
	}
	m = wbType(t, m, "临时")
	m = wbKey(t, m, tea.KeyEsc)
	if api.rejectedID != "" || m.reason != "" {
		t.Fatalf("esc should cancel reject: id=%q reason=%q", api.rejectedID, m.reason)
	}

	// Reject with reason and backspace/space handling.
	m = wbKey(t, m, tea.KeyRunes, 'x')
	m = wbType(t, m, "needsx")
	m = wbKey(t, m, tea.KeyBackspace)
	m = wbKey(t, m, tea.KeySpace)
	m = wbType(t, m, "单测")
	m = wbKey(t, m, tea.KeyEnter)
	if api.rejectedID != "tk-9" || api.rejectedNote != "needs 单测" {
		t.Fatalf("reject = (%q, %q), want (tk-9, %q)", api.rejectedID, api.rejectedNote, "needs 单测")
	}
	if !strings.Contains(m.View(), "已驳回工单 tk-9 → rejected") || !strings.Contains(m.View(), "暂无待审工单") {
		t.Fatalf("unexpected view after reject:\n%s", m.View())
	}
}

func TestWorkbenchRefreshErrorsAndQuit(t *testing.T) {
	api := &fakeWorkbenchAPI{
		tickets: []Ticket{
			{ID: "tk-1", Status: "pending", Summary: "第一条"},
			{ID: "tk-2", Status: "pending", Summary: "第二条"},
		},
		inboxErr: errors.New("inbox offline"),
	}
	dc := &fakeDaemonControl{status: daemon.ServiceStatus{State: "stopped", Cursor: 2}}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{ServerURL: "http://127.0.0.1:8080", API: api, Daemon: dc}))

	// Partial error keeps loaded tickets and reports inbox error.
	if !strings.Contains(m.View(), "tk-1") || !strings.Contains(m.View(), "inbox offline") {
		t.Fatalf("expected tickets + partial error:\n%s", m.View())
	}

	// Refresh via 'r' clears error once inbox recovers.
	api.inboxErr = nil
	api.inbox = []daemon.InboxItem{{Seq: 3, Kind: "notice", Payload: map[string]any{"title": "恢复"}}}
	m = wbKey(t, m, tea.KeyRunes, 'r')
	if strings.Contains(m.View(), "inbox offline") || !strings.Contains(m.View(), "通知收件箱 (1)") {
		t.Fatalf("refresh did not recover:\n%s", m.View())
	}

	// Action error displays message and leaves confirm mode.
	api.approveErr = errors.New("role mismatch")
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyEnter)
	if !strings.Contains(m.View(), "role mismatch") || strings.Contains(m.View(), "确认批准") {
		t.Fatalf("approve error view unexpected:\n%s", m.View())
	}

	// Approve succeeds but list refresh fails: keeps notice, drops acted ticket, clamps selection.
	api.approveErr = nil
	m = wbKey(t, m, tea.KeyRunes, 'j') // select tk-2 (index 1)
	api.listErr = errors.New("server busy")
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyEnter)
	if !strings.Contains(m.View(), "已批准工单 tk-2") || !strings.Contains(m.View(), "server busy") {
		t.Fatalf("expected action notice + refresh err:\n%s", m.View())
	}
	if len(m.tickets) != 1 || m.tickets[0].ID != "tk-1" || m.selTicket != 0 {
		t.Fatalf("selection not clamped: tickets=%+v sel=%d", m.tickets, m.selTicket)
	}

	// Stale data message is ignored.
	staleReq := m.reqID - 1
	next, _ := m.Update(wbDataMsg{reqID: staleReq, err: errors.New("stale error")})
	m = next.(WorkbenchModel)
	if strings.Contains(m.View(), "stale error") {
		t.Fatalf("stale response overwrote view:\n%s", m.View())
	}

	// Quit via 'q' and Ctrl+C during reject prompt.
	_, qCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if qCmd == nil {
		t.Fatal("q should return tea.Quit")
	}
	if _, ok := qCmd().(tea.QuitMsg); !ok {
		t.Fatal("q command did not produce tea.QuitMsg")
	}
	m = wbKey(t, m, tea.KeyRunes, 'x')
	_, ctrlCCmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if ctrlCCmd == nil {
		t.Fatal("ctrl+c should quit during reject mode")
	}
	if _, ok := ctrlCCmd().(tea.QuitMsg); !ok {
		t.Fatal("ctrl+c did not produce tea.QuitMsg")
	}
}

func TestWorkbenchDaemonTopBarAndControls(t *testing.T) {
	api := &fakeWorkbenchAPI{}
	dc := &fakeDaemonControl{status: daemon.ServiceStatus{State: "stopped", Cursor: 4}}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{ServerURL: "http://127.0.0.1:8080", API: api, Daemon: dc}))

	if !strings.Contains(m.View(), "Daemon: 未运行 | 游标 4") {
		t.Fatalf("expected stopped daemon bar:\n%s", m.View())
	}

	// Test while stopped reports actionable error.
	m = wbKey(t, m, tea.KeyRunes, 't')
	if !strings.Contains(m.View(), "未运行") {
		t.Fatalf("expected not-running error on test:\n%s", m.View())
	}

	// Start via 's'.
	m = wbKey(t, m, tea.KeyRunes, 's')
	if !strings.Contains(m.View(), "Daemon: 运行中 | PID 9001") || !strings.Contains(m.View(), "后台守护进程已启动（PID 9001）") {
		t.Fatalf("expected running daemon bar after start:\n%s", m.View())
	}

	// Duplicate start shows already-running notice cleanly.
	m = wbKey(t, m, tea.KeyRunes, 's')
	if !strings.Contains(m.View(), "已在运行") {
		t.Fatalf("expected already-running notice:\n%s", m.View())
	}

	// Send test notification via 't'.
	m = wbKey(t, m, tea.KeyRunes, 't')
	if !strings.Contains(m.View(), "已发送测试弹窗：HBots 测试通知") {
		t.Fatalf("expected test notification feedback:\n%s", m.View())
	}

	// Stop via 'S'.
	m = wbKey(t, m, tea.KeyRunes, 'S')
	if !strings.Contains(m.View(), "Daemon: 未运行") || !strings.Contains(m.View(), "后台守护进程已停止") {
		t.Fatalf("expected stopped daemon after S:\n%s", m.View())
	}
}

func TestWorkbenchRealDaemonSockAndQuitDoesNotStopDaemon(t *testing.T) {
	tmp, err := os.MkdirTemp("", "hbtui-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	sock := filepath.Join(tmp, "daemon.sock")
	statePath := filepath.Join(tmp, "daemon-state.json")

	notifier := &recordingNotifier{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- daemon.RunService(ctx, daemon.ServiceOptions{
			Puller:     staticInboxClient{},
			Notifier:   notifier,
			SocketPath: sock,
			StatePath:  statePath,
			ServerURL:  "http://127.0.0.1:8080",
			Interval:   50 * time.Millisecond,
		})
	}()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if st, perr := daemon.Probe(context.Background(), sock, statePath, ""); perr == nil && st.State == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	ctrl := &LocalDaemonControl{SocketPath: sock, StatePath: statePath}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{
		ServerURL: "http://127.0.0.1:8080", API: &fakeWorkbenchAPI{}, Daemon: ctrl,
	}))
	if !strings.Contains(m.View(), "Daemon: 运行中 | PID ") {
		t.Fatalf("expected real daemon running in top bar:\n%s", m.View())
	}

	// Trigger real POST /test over daemon.sock.
	m = wbKey(t, m, tea.KeyRunes, 't')
	if !strings.Contains(m.View(), "已发送测试弹窗") {
		t.Fatalf("expected test notification feedback:\n%s", m.View())
	}
	if n := notifier.count(); n != 1 {
		t.Fatalf("notifier calls = %d, want 1", n)
	}

	// Quit TUI ('q') and confirm background daemon is STILL running!
	_, quitCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if quitCmd == nil {
		t.Fatal("expected quit command")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatal("expected tea.QuitMsg")
	}
	stAfterQuit, err := daemon.Probe(context.Background(), sock, statePath, "")
	if err != nil || stAfterQuit.State != "running" {
		t.Fatalf("daemon should remain running after TUI quits, got st=%+v err=%v", stAfterQuit, err)
	}

	// Stop daemon via 'S' over real daemon.sock.
	m = wbKey(t, m, tea.KeyRunes, 'S')
	if !strings.Contains(m.View(), "Daemon: 未运行") || !strings.Contains(m.View(), "后台守护进程已停止") {
		t.Fatalf("expected daemon stopped after S:\n%s", m.View())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon RunService returned error: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("daemon did not exit after stop")
	}
}

func TestHTTPWorkbenchClientContractAndRedaction(t *testing.T) {
	const secretTok = "bg_tui_secret_token_98"
	var gotCalls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretTok {
			http.Error(w, `{"error":"bad token `+secretTok+`"}`, http.StatusUnauthorized)
			return
		}
		var req struct {
			Pipeline string         `json:"pipeline"`
			Inputs   map[string]any `json:"inputs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotCalls = append(gotCalls, r.URL.Path+":"+req.Pipeline)
		w.Header().Set("Content-Type", "application/json")
		switch req.Pipeline {
		case "ticket.list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"tickets": []map[string]any{{"id": "tk-1", "status": "pending", "approver_role": "approver", "summary": "deploy"}}},
			})
		case "ticket.get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"id": req.Inputs["id"], "status": "pending", "summary": "deploy-full"},
			})
		case "ticket.approve":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"id": req.Inputs["id"], "status": "approved", "decided_by": "u1"},
			})
		case "ticket.reject":
			if req.Inputs["note"] != "missing tests" {
				http.Error(w, `{"error":"unexpected note"}`, http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"id": req.Inputs["id"], "status": "rejected", "decided_by": "u1"},
			})
		case "notify.pull":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"messages": []map[string]any{{"seq": 5, "kind": "approval", "payload": map[string]any{"title": "请审批"}}}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "failed"})
		}
	}))
	defer srv.Close()

	cl := &HTTPWorkbenchClient{
		API:   httpapi.New(httpapi.Config{BaseURL: srv.URL, Token: secretTok}),
		Token: secretTok,
	}
	tickets, err := cl.ListPendingTickets(context.Background())
	if err != nil || len(tickets) != 1 || tickets[0].ID != "tk-1" {
		t.Fatalf("ListPendingTickets = %+v, %v", tickets, err)
	}
	got, err := cl.GetTicket(context.Background(), "tk-1")
	if err != nil || got.Summary != "deploy-full" {
		t.Fatalf("GetTicket = %+v, %v", got, err)
	}
	approved, err := cl.ApproveTicket(context.Background(), "tk-1", "")
	if err != nil || approved.Status != "approved" {
		t.Fatalf("ApproveTicket = %+v, %v", approved, err)
	}
	rejected, err := cl.RejectTicket(context.Background(), "tk-1", "missing tests")
	if err != nil || rejected.Status != "rejected" {
		t.Fatalf("RejectTicket = %+v, %v", rejected, err)
	}
	msgs, err := cl.ListInbox(context.Background())
	if err != nil || len(msgs) != 1 || msgs[0].Seq != 5 {
		t.Fatalf("ListInbox = %+v, %v", msgs, err)
	}
	wantCalls := []string{"/v1/query:ticket.list", "/v1/query:ticket.get", "/v1/command:ticket.approve", "/v1/command:ticket.reject", "/v1/query:notify.pull"}
	if strings.Join(gotCalls, ",") != strings.Join(wantCalls, ",") {
		t.Fatalf("calls = %v, want %v", gotCalls, wantCalls)
	}

	// Token must be redacted from HTTP errors.
	bad := &HTTPWorkbenchClient{API: httpapi.New(httpapi.Config{BaseURL: srv.URL, Token: "wrong"}), Token: secretTok}
	_, err = bad.ListPendingTickets(context.Background())
	if err == nil || strings.Contains(err.Error(), secretTok) {
		t.Fatalf("expected redacted error, got %v", err)
	}
}

func TestHTTPWorkbenchClientAndModelAsyncDecisionNotReportedCompleted(t *testing.T) {
	var (
		mu          sync.Mutex
		failList    bool
		approveMode = "202_pending"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pipeline string         `json:"pipeline"`
			Inputs   map[string]any `json:"inputs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		fl, am := failList, approveMode
		mu.Unlock()
		switch req.Pipeline {
		case "ticket.list":
			if fl {
				http.Error(w, `{"error":"list temporarily unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"tickets": []map[string]any{{"id": "tk-async", "status": "pending", "approver_role": "approver", "summary": "异步发布"}}},
			})
		case "notify.pull":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": map[string]any{"messages": []any{}},
			})
		case "ticket.approve":
			switch am {
			case "202_empty":
				w.WriteHeader(http.StatusAccepted)
			default:
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{"run_id": "run-202", "status": "pending"})
			}
		case "ticket.reject":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"run_id": "run-running", "status": "running"})
		}
	}))
	defer srv.Close()

	cl := &HTTPWorkbenchClient{API: httpapi.New(httpapi.Config{BaseURL: srv.URL, Token: "tok"}), Token: "tok"}

	// Direct client call: HTTP 202 + status=pending must return AsyncCommandError.
	_, err := cl.ApproveTicket(context.Background(), "tk-async", "")
	var asyncErr *AsyncCommandError
	if !errors.As(err, &asyncErr) || asyncErr.Status != "pending" || asyncErr.RunID != "run-202" {
		t.Fatalf("ApproveTicket err = %v, want *AsyncCommandError(pending, run-202)", err)
	}
	if strings.Contains(err.Error(), "已批准") {
		t.Fatalf("async error must not report completed: %v", err)
	}

	// Direct client call: HTTP 200 + status=running must return AsyncCommandError.
	_, err = cl.RejectTicket(context.Background(), "tk-async", "wait")
	asyncErr = nil
	if !errors.As(err, &asyncErr) || asyncErr.Status != "running" || asyncErr.RunID != "run-running" {
		t.Fatalf("RejectTicket err = %v, want *AsyncCommandError(running, run-running)", err)
	}

	// Direct client call: bare HTTP 202 with empty body must also return AsyncCommandError.
	mu.Lock()
	approveMode = "202_empty"
	mu.Unlock()
	_, err = cl.ApproveTicket(context.Background(), "tk-async", "")
	asyncErr = nil
	if !errors.As(err, &asyncErr) || asyncErr.Status != "pending" {
		t.Fatalf("empty 202 err = %v, want *AsyncCommandError(pending)", err)
	}
	mu.Lock()
	approveMode = "202_pending"
	mu.Unlock()

	// WorkbenchModel: HTTP 202 approve must NOT claim 已批准 and must keep ticket in list.
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{ServerURL: srv.URL, API: cl}))
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyRunes, 'y')
	view := m.View()
	if strings.Contains(view, "已批准") {
		t.Fatalf("async approve falsely reported completed:\n%s", view)
	}
	for _, want := range []string{"审批请求已提交，正在后台异步执行，请按 r 刷新查看最终结果", "run-202", "status=pending", "tk-async"} {
		if !strings.Contains(view, want) {
			t.Fatalf("async approve view missing %q:\n%s", want, view)
		}
	}
	if len(m.tickets) != 1 || m.tickets[0].ID != "tk-async" {
		t.Fatalf("async approve should not drop pending ticket: %+v", m.tickets)
	}

	// Even when follow-up refresh fails, async approve must NOT optimistically delete ticket.
	mu.Lock()
	failList = true
	mu.Unlock()
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyEnter)
	view = m.View()
	if strings.Contains(view, "已批准") || len(m.tickets) != 1 || !strings.Contains(view, "list temporarily unavailable") {
		t.Fatalf("async approve + refresh failure mishandled (tickets=%+v):\n%s", m.tickets, view)
	}
	mu.Lock()
	failList = false
	mu.Unlock()

	// WorkbenchModel: HTTP 200 status=running reject must NOT claim 已驳回.
	m = wbKey(t, m, tea.KeyRunes, 'x')
	m = wbType(t, m, "核查")
	m = wbKey(t, m, tea.KeyEnter)
	view = m.View()
	if strings.Contains(view, "已驳回") {
		t.Fatalf("async reject falsely reported completed:\n%s", view)
	}
	if !strings.Contains(view, "审批请求已提交，正在后台异步执行，请按 r 刷新查看最终结果") || !strings.Contains(view, "status=running") {
		t.Fatalf("async reject view missing pending feedback:\n%s", view)
	}
}

func TestWorkbenchStaleDaemonProbeIgnoredAfterControl(t *testing.T) {
	api := &fakeWorkbenchAPI{}
	dc := &fakeDaemonControl{status: daemon.ServiceStatus{State: "stopped", Cursor: 3}}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{
		ServerURL: "http://127.0.0.1:8080", API: api, Daemon: dc,
	}))
	m.pollInterval = 20 * time.Millisecond

	// 1. Trigger a periodic poll while daemon is stopped, capture its probe result BEFORE starting daemon.
	nextModel, tickCmd := m.Update(wbTickMsg{})
	m = nextModel.(WorkbenchModel)
	staleStoppedMsg := extractDaemonMsg(t, tickCmd)
	if staleStoppedMsg.status.State != "stopped" || !staleStoppedMsg.isPoll {
		t.Fatalf("expected stopped poll msg, got %+v", staleStoppedMsg)
	}

	// User starts daemon via 's' -> advances daemonGen and updates state to running.
	m = wbKey(t, m, tea.KeyRunes, 's')
	if !strings.Contains(m.View(), "Daemon: 运行中 | PID 9001") || !strings.Contains(m.View(), "后台守护进程已启动（PID 9001）") {
		t.Fatalf("expected running daemon after s:\n%s", m.View())
	}

	// Late-arriving stale stopped poll (and stale poll error) must be dropped!
	nextModel, _ = m.Update(staleStoppedMsg)
	m = nextModel.(WorkbenchModel)
	nextModel, _ = m.Update(wbDaemonMsg{gen: staleStoppedMsg.gen, isPoll: true, err: errors.New("stale socket timeout")})
	m = nextModel.(WorkbenchModel)
	view := m.View()
	if !strings.Contains(view, "Daemon: 运行中 | PID 9001") || !strings.Contains(view, "后台守护进程已启动（PID 9001）") || strings.Contains(view, "stale socket timeout") {
		t.Fatalf("stale poll overwrote start result:\n%s", view)
	}

	// 2. Reverse direction: capture running poll BEFORE stopping daemon via 'S'.
	nextModel, tickCmd = m.Update(wbTickMsg{})
	m = nextModel.(WorkbenchModel)
	staleRunningMsg := extractDaemonMsg(t, tickCmd)
	if staleRunningMsg.status.State != "running" {
		t.Fatalf("expected running poll msg, got %+v", staleRunningMsg)
	}
	m = wbKey(t, m, tea.KeyRunes, 'S')
	if !strings.Contains(m.View(), "Daemon: 未运行") || !strings.Contains(m.View(), "后台守护进程已停止") {
		t.Fatalf("expected stopped daemon after S:\n%s", m.View())
	}
	nextModel, _ = m.Update(staleRunningMsg)
	m = nextModel.(WorkbenchModel)
	if !strings.Contains(m.View(), "Daemon: 未运行") || !strings.Contains(m.View(), "后台守护进程已停止") {
		t.Fatalf("stale running poll overwrote stop result:\n%s", m.View())
	}

	// 3. A tick arriving while a daemon control operation is in-flight must NOT invalidate its gen.
	nextModel, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = nextModel.(WorkbenchModel)
	if !m.daemonBusy || startCmd == nil {
		t.Fatalf("expected in-flight daemon start: busy=%v cmd=%v", m.daemonBusy, startCmd)
	}
	genDuringStart := m.daemonGen
	nextModel, _ = m.Update(wbTickMsg{})
	m = nextModel.(WorkbenchModel)
	if m.daemonGen != genDuringStart {
		t.Fatalf("tick while daemonBusy bumped daemonGen from %d to %d", genDuringStart, m.daemonGen)
	}
	m = drainWB(t, m, startCmd)
	if m.daemonBusy || !strings.Contains(m.View(), "Daemon: 运行中 | PID 9001") {
		t.Fatalf("in-flight start did not settle cleanly: busy=%v\n%s", m.daemonBusy, m.View())
	}
}

func TestWorkbenchDaemonFeedbackIsolatedFromTicketStatus(t *testing.T) {
	api := &fakeWorkbenchAPI{
		tickets:    []Ticket{{ID: "tk-1", Status: "pending", ApproverRole: "approver", Summary: "核心变更"}},
		approveErr: errors.New("工单审批权限不足"),
	}
	dc := &fakeDaemonControl{status: daemon.ServiceStatus{State: "stopped", Cursor: 4}}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{
		ServerURL: "http://127.0.0.1:8080", API: api, Daemon: dc,
	}))

	// Create an unresolved ticket error in main workspace status bar.
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyEnter)
	if !strings.Contains(m.View(), "错误: 工单审批权限不足") {
		t.Fatalf("expected ticket error:\n%s", m.View())
	}

	// Daemon error ('t' while stopped) renders in daemon bar without overwriting ticket error.
	m = wbKey(t, m, tea.KeyRunes, 't')
	view := m.View()
	if !strings.Contains(view, "错误: 工单审批权限不足") || !strings.Contains(view, "请先按 s 启动") {
		t.Fatalf("daemon error clobbered ticket error:\n%s", view)
	}

	// Daemon start ('s') renders notice in daemon bar without clearing unresolved ticket error.
	m = wbKey(t, m, tea.KeyRunes, 's')
	view = m.View()
	if !strings.Contains(view, "错误: 工单审批权限不足") || !strings.Contains(view, "后台守护进程已启动（PID 9001）") {
		t.Fatalf("daemon start clobbered unresolved ticket error:\n%s", view)
	}

	// Daemon test ('t') renders notice in daemon bar without clearing ticket error.
	m = wbKey(t, m, tea.KeyRunes, 't')
	view = m.View()
	if !strings.Contains(view, "错误: 工单审批权限不足") || !strings.Contains(view, "已发送测试弹窗：HBots 测试通知") {
		t.Fatalf("daemon test clobbered unresolved ticket error:\n%s", view)
	}

	// Ticket approval succeeds: updates main workspace notice/errText without clearing daemon bar notice.
	api.approveErr = nil
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyRunes, 'y')
	view = m.View()
	if strings.Contains(view, "错误: 工单审批权限不足") || !strings.Contains(view, "状态: 已批准工单 tk-1 → approved") || !strings.Contains(view, "已发送测试弹窗：HBots 测试通知") {
		t.Fatalf("ticket success clobbered daemon notice or failed to clear ticket error:\n%s", view)
	}

	// Daemon stop ('S') updates daemon bar without overwriting ticket notice.
	m = wbKey(t, m, tea.KeyRunes, 'S')
	view = m.View()
	if !strings.Contains(view, "状态: 已批准工单 tk-1 → approved") || !strings.Contains(view, "后台守护进程已停止") {
		t.Fatalf("daemon stop clobbered ticket notice:\n%s", view)
	}
}

func TestWorkbenchDaemonActionErrorPersistsAcrossProbes(t *testing.T) {
	api := &fakeWorkbenchAPI{}
	dc := &fakeDaemonControl{status: daemon.ServiceStatus{State: "stopped", Cursor: 4}}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{
		ServerURL: "http://127.0.0.1:8080", API: api, Daemon: dc,
	}))
	m.pollInterval = 20 * time.Millisecond

	// User-triggered daemon action fails ('t' while stopped) -> sets action daemonErr.
	m = wbKey(t, m, tea.KeyRunes, 't')
	if !m.daemonErrFromAction || !strings.Contains(m.daemonErr, "请先按 s 启动") {
		t.Fatalf("expected action daemonErr, got err=%q fromAction=%v", m.daemonErr, m.daemonErrFromAction)
	}

	// Subsequent successful periodic probe refreshes status without clearing action daemonErr.
	dc.status.Cursor = 9
	nextModel, tickCmd := m.Update(wbTickMsg{})
	m = nextModel.(WorkbenchModel)
	pollMsg := extractDaemonMsg(t, tickCmd)
	nextModel, _ = m.Update(pollMsg)
	m = nextModel.(WorkbenchModel)
	view := m.View()
	if m.daemonStatus.Cursor != 9 || !strings.Contains(view, "游标 9") {
		t.Fatalf("expected probe to refresh daemon status:\n%s", view)
	}
	if !m.daemonErrFromAction || !strings.Contains(view, "请先按 s 启动") {
		t.Fatalf("successful daemon probe cleared action daemonErr (err=%q fromAction=%v):\n%s", m.daemonErr, m.daemonErrFromAction, view)
	}

	// Manual refresh ('r') also runs a daemon probe and must not clear action daemonErr.
	m = wbKey(t, m, tea.KeyRunes, 'r')
	if !m.daemonErrFromAction || !strings.Contains(m.View(), "请先按 s 启动") {
		t.Fatalf("manual refresh probe cleared action daemonErr:\n%s", m.View())
	}

	// A new user-triggered daemon control ('s') clears the previous action error once initiated/succeeded.
	m = wbKey(t, m, tea.KeyRunes, 's')
	view = m.View()
	if m.daemonErr != "" || m.daemonErrFromAction || strings.Contains(view, "请先按 s 启动") || !strings.Contains(view, "后台守护进程已启动（PID 9001）") {
		t.Fatalf("new daemon action did not clear previous action error (err=%q fromAction=%v):\n%s", m.daemonErr, m.daemonErrFromAction, view)
	}

	// By contrast, a probe-originated error IS cleared once a later probe succeeds.
	dc.statusErr = errors.New("probe socket timeout")
	nextModel, tickCmd = m.Update(wbTickMsg{})
	m = nextModel.(WorkbenchModel)
	nextModel, _ = m.Update(extractDaemonMsg(t, tickCmd))
	m = nextModel.(WorkbenchModel)
	if m.daemonErrFromAction || !strings.Contains(m.View(), "probe socket timeout") {
		t.Fatalf("expected probe error, got err=%q fromAction=%v:\n%s", m.daemonErr, m.daemonErrFromAction, m.View())
	}
	dc.statusErr = nil
	nextModel, tickCmd = m.Update(wbTickMsg{})
	m = nextModel.(WorkbenchModel)
	nextModel, _ = m.Update(extractDaemonMsg(t, tickCmd))
	m = nextModel.(WorkbenchModel)
	if m.daemonErr != "" || strings.Contains(m.View(), "probe socket timeout") {
		t.Fatalf("successful probe did not clear probe error:\n%s", m.View())
	}
}

func TestWorkbenchAsyncApprovalNoticeClearedOnRefresh(t *testing.T) {
	api := &fakeWorkbenchAPI{
		tickets: []Ticket{
			{ID: "tk-async-1", Status: "pending", ApproverRole: "approver", Summary: "异步审批 202"},
			{ID: "tk-async-2", Status: "pending", ApproverRole: "approver", Summary: "异步驳回 pending"},
			{ID: "tk-sync-3", Status: "pending", ApproverRole: "approver", Summary: "同步审批"},
		},
		approveErr: &AsyncCommandError{Pipeline: "ticket.approve", Status: "pending", RunID: "run-202"},
	}
	m := initWorkbench(t, NewWorkbench(context.Background(), WorkbenchOptions{
		ServerURL: "http://127.0.0.1:8080", API: api,
	}))

	// 1. Async approve (HTTP 202 / AsyncCommandError) sets async waiting notice.
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyRunes, 'y')
	if !m.asyncNotice || !strings.Contains(m.View(), "正在后台异步执行，请按 r 刷新查看最终结果") {
		t.Fatalf("expected async waiting notice after 202 approve:\n%s", m.View())
	}

	// Manual refresh ('r') succeeds -> clears stale async waiting notice and reflects updated ticket list.
	api.approveErr = nil
	api.drop("tk-async-1")
	m = wbKey(t, m, tea.KeyRunes, 'r')
	view := m.View()
	if m.asyncNotice || m.notice != "" || strings.Contains(view, "正在后台异步执行") || strings.Contains(view, "请按 r 刷新查看最终结果") {
		t.Fatalf("async waiting notice survived refresh (notice=%q async=%v):\n%s", m.notice, m.asyncNotice, view)
	}
	if strings.Contains(view, "tk-async-1") || !strings.Contains(view, "tk-async-2") {
		t.Fatalf("expected refreshed ticket list:\n%s", view)
	}

	// 2. Async reject returning non-terminal pending ticket status also clears on refresh.
	api.rejectRes = &Ticket{ID: "tk-async-2", Status: "pending"}
	m = wbKey(t, m, tea.KeyRunes, 'x')
	m = wbType(t, m, "异步核查")
	m = wbKey(t, m, tea.KeyEnter)
	if !m.asyncNotice || !strings.Contains(m.View(), "正在后台异步执行，请按 r 刷新查看最终结果") {
		t.Fatalf("expected async waiting notice after pending reject:\n%s", m.View())
	}
	api.rejectRes = nil
	api.drop("tk-async-2")
	m = wbKey(t, m, tea.KeyRunes, 'r')
	if m.asyncNotice || m.notice != "" || strings.Contains(m.View(), "正在后台异步执行") {
		t.Fatalf("pending reject async notice survived refresh (notice=%q async=%v):\n%s", m.notice, m.asyncNotice, m.View())
	}

	// 3. Synchronous approval notice is preserved and not marked async.
	m = wbKey(t, m, tea.KeyRunes, 'a')
	m = wbKey(t, m, tea.KeyRunes, 'y')
	if m.asyncNotice || !strings.Contains(m.View(), "已批准工单 tk-sync-3 → approved") {
		t.Fatalf("sync approve notice broken (notice=%q async=%v):\n%s", m.notice, m.asyncNotice, m.View())
	}
}

func extractDaemonMsg(t *testing.T, cmd tea.Cmd) wbDaemonMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected non-nil tea.Cmd")
	}
	msg := cmd()
	if dm, ok := msg.(wbDaemonMsg); ok {
		return dm
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if dm, ok := c().(wbDaemonMsg); ok {
				return dm
			}
		}
	}
	t.Fatalf("no wbDaemonMsg found in cmd result %T", msg)
	return wbDaemonMsg{}
}

type fakeWorkbenchAPI struct {
	tickets      []Ticket
	detailByID   map[string]Ticket
	inbox        []daemon.InboxItem
	gotID        string
	approvedID   string
	rejectedID   string
	rejectedNote string
	listErr      error
	inboxErr     error
	approveErr   error
	rejectRes    *Ticket
}

func (f *fakeWorkbenchAPI) ListPendingTickets(context.Context) ([]Ticket, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]Ticket(nil), f.tickets...), nil
}

func (f *fakeWorkbenchAPI) GetTicket(_ context.Context, id string) (Ticket, error) {
	f.gotID = id
	if t, ok := f.detailByID[id]; ok {
		return t, nil
	}
	for _, t := range f.tickets {
		if t.ID == id {
			return t, nil
		}
	}
	return Ticket{}, errors.New("ticket not found")
}

func (f *fakeWorkbenchAPI) ApproveTicket(_ context.Context, id, _ string) (Ticket, error) {
	if f.approveErr != nil {
		return Ticket{}, f.approveErr
	}
	f.approvedID = id
	f.drop(id)
	return Ticket{ID: id, Status: "approved", DecidedBy: "approver-1"}, nil
}

func (f *fakeWorkbenchAPI) RejectTicket(_ context.Context, id, note string) (Ticket, error) {
	f.rejectedID = id
	f.rejectedNote = note
	if f.rejectRes != nil {
		return *f.rejectRes, nil
	}
	f.drop(id)
	return Ticket{ID: id, Status: "rejected", DecidedBy: "approver-1", DecisionNote: note}, nil
}

func (f *fakeWorkbenchAPI) ListInbox(context.Context) ([]daemon.InboxItem, error) {
	if f.inboxErr != nil {
		return nil, f.inboxErr
	}
	return append([]daemon.InboxItem(nil), f.inbox...), nil
}

func (f *fakeWorkbenchAPI) drop(id string) {
	kept := f.tickets[:0]
	for _, t := range f.tickets {
		if t.ID != id {
			kept = append(kept, t)
		}
	}
	f.tickets = kept
}

type fakeDaemonControl struct {
	status    daemon.ServiceStatus
	statusErr error
}

func (d *fakeDaemonControl) Status(context.Context) (daemon.ServiceStatus, error) {
	if d.statusErr != nil {
		return daemon.ServiceStatus{}, d.statusErr
	}
	return d.status, nil
}
func (d *fakeDaemonControl) Start(context.Context) (daemon.ServiceStatus, error) {
	if d.status.State == "running" {
		return daemon.ServiceStatus{}, localipc.ErrAlreadyRunning
	}
	d.status = daemon.ServiceStatus{OK: true, State: "running", PID: 9001, Cursor: d.status.Cursor, LastPollAt: time.Now()}
	return d.status, nil
}
func (d *fakeDaemonControl) Stop(context.Context) error {
	if d.status.State != "running" {
		return localipc.ErrNotRunning
	}
	d.status = daemon.ServiceStatus{State: "stopped", Cursor: d.status.Cursor}
	return nil
}
func (d *fakeDaemonControl) Test(context.Context) (daemon.TestResult, error) {
	if d.status.State != "running" {
		return daemon.TestResult{}, localipc.ErrNotRunning
	}
	return daemon.TestResult{OK: true, Title: "HBots 测试通知", Body: "ok"}, nil
}

type staticInboxClient struct{}

func (staticInboxClient) PullUnread(context.Context, int64) ([]daemon.InboxItem, error) {
	return nil, nil
}

type recordingNotifier struct {
	mu    sync.Mutex
	calls int
}

func (n *recordingNotifier) Notify(context.Context, string, string) error {
	n.mu.Lock()
	n.calls++
	n.mu.Unlock()
	return nil
}

func (n *recordingNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls
}

func initWorkbench(t *testing.T, m WorkbenchModel) WorkbenchModel {
	t.Helper()
	return drainWB(t, m, m.Init())
}

func wbKey(t *testing.T, m WorkbenchModel, typ tea.KeyType, runes ...rune) WorkbenchModel {
	t.Helper()
	msg := tea.KeyMsg{Type: typ}
	if typ == tea.KeyRunes {
		msg.Runes = runes
	}
	next, cmd := m.Update(msg)
	return drainWB(t, next.(WorkbenchModel), cmd)
}

func wbType(t *testing.T, m WorkbenchModel, text string) WorkbenchModel {
	t.Helper()
	for _, r := range text {
		m = wbKey(t, m, tea.KeyRunes, r)
	}
	return m
}

func drainWB(t *testing.T, m WorkbenchModel, cmd tea.Cmd) WorkbenchModel {
	t.Helper()
	for cmd != nil {
		done := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { done <- c() }(cmd)
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("workbench command timed out")
		}
		if msg == nil {
			return m
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				m = drainWB(t, m, c)
			}
			return m
		}
		next, nextCmd := m.Update(msg)
		m = next.(WorkbenchModel)
		cmd = nextCmd
	}
	return m
}
