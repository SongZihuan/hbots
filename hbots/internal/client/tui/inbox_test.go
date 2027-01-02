package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
)

func TestInboxListAndDetailShowAntiSpoofFields(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)

	view := m.View()
	for _, want := range []string{"待审工单", "acme/app", "#12", "ship it", "pending", "详情", "abc123", "+10/-2", "3 files", "passed", "squash", "https://github.com/acme/app/pull/12", "flow-1"} {
		if !strings.Contains(view, want) {
			t.Fatalf("workbench missing %q:\n%s", want, view)
		}
	}

	m = sendKey(t, m, tea.KeyEnter)
	detail := m.View()
	for _, want := range []string{"锁定快照 head_sha: abc123", "检查: passed"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail missing %q:\n%s", want, detail)
		}
	}
}

func TestApproveRefreshesInbox(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m = sendKey(t, m, tea.KeyRunes, 'a')
	if api.approved != "" {
		t.Fatalf("approve must wait for confirmation, approved=%q", api.approved)
	}
	if !strings.Contains(m.View(), "确认批准") {
		t.Fatalf("expected approve confirmation:\n%s", m.View())
	}
	m = sendKey(t, m, tea.KeyEnter)
	if api.approved != "flow-1" {
		t.Fatalf("approved=%q", api.approved)
	}
	if !strings.Contains(m.View(), "已批准") {
		t.Fatalf("missing approve result:\n%s", m.View())
	}
	if strings.Contains(m.View(), "ship it") {
		t.Fatalf("approved ticket should leave pending list:\n%s", m.View())
	}
}

func TestRejectAsksReasonThenRefreshes(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m = sendKey(t, m, tea.KeyRunes, 'r')
	if !strings.Contains(m.View(), "驳回原因") {
		t.Fatalf("expected reject prompt:\n%s", m.View())
	}
	m = typeText(t, m, "needs tests")
	m = sendKey(t, m, tea.KeyEnter)
	if api.rejected != "flow-1" || api.reason != "needs tests" {
		t.Fatalf("reject call: id=%q reason=%q", api.rejected, api.reason)
	}
	if !strings.Contains(m.View(), "已驳回") {
		t.Fatalf("missing reject result:\n%s", m.View())
	}
}

func TestStaleRefreshDoesNotOverrideAction(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	staleID := m.reqID
	m.reqID++
	m.busy = true
	next, _ := m.Update(resultMsg{reqID: staleID, tickets: []approval.Ticket{sampleTicket()}, err: errString("stale")})
	m = next.(inboxModel)
	if !m.busy {
		t.Fatal("stale refresh cleared busy")
	}
	if strings.Contains(m.View(), "stale") {
		t.Fatalf("stale refresh overwrote state:\n%s", m.View())
	}
}

func TestRefreshFailureClampsSelectionAfterDroppingLastTicket(t *testing.T) {
	first := sampleTicket()
	second := sampleTicket()
	second.FlowID, second.Title, second.PRNumber = "flow-2", "second pr", 13
	api := &fakeAPI{tickets: []approval.Ticket{first, second}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m.selected = 1
	api.pullErr = errString("gateway down")
	m = confirmApprove(t, m)
	if m.selected < 0 || m.selected >= len(m.tickets) {
		t.Fatalf("selected=%d tickets=%d", m.selected, len(m.tickets))
	}
	if m.current() == nil || m.current().FlowID != "flow-1" {
		t.Fatalf("expected remaining ticket to stay selectable, got %+v selected=%d", m.tickets, m.selected)
	}
}

func TestRefreshFailureKeepsSuccessfulAction(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}, pullErr: errString("gateway down")}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	api.pullErr = nil
	m = applyInit(t, m)
	api.pullErr = errString("gateway down")
	m = confirmApprove(t, m)
	view := m.View()
	if !strings.Contains(view, "已批准") || !strings.Contains(view, "刷新列表失败") || !strings.Contains(view, "gateway down") {
		t.Fatalf("missing success+refresh failure:\n%s", view)
	}
	if strings.Contains(view, "ship it") {
		t.Fatalf("acted ticket should leave local inbox:\n%s", view)
	}
}

func TestInterruptedApprovalStaysActionable(t *testing.T) {
	ticket := sampleTicket()
	ticket.Status = "approved"
	api := &fakeAPI{tickets: []approval.Ticket{ticket}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	if !strings.Contains(m.View(), "[approved]") {
		t.Fatalf("approved ticket missing:\n%s", m.View())
	}
	m = confirmApprove(t, m)
	if api.approved != "flow-1" {
		t.Fatalf("retry approve=%q", api.approved)
	}
	if !strings.Contains(m.View(), "已批准") {
		t.Fatalf("missing retry result:\n%s", m.View())
	}
}

func TestActionErrorIsShown(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}, approveErr: errString("guard denied")}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m = confirmApprove(t, m)
	if !strings.Contains(m.View(), "guard denied") {
		t.Fatalf("missing error:\n%s", m.View())
	}
	if strings.Contains(m.View(), "确认批准") {
		t.Fatalf("failed approve should leave confirmation:\n%s", m.View())
	}
	api.approveErr = nil
	_ = sendKey(t, m, tea.KeyEnter)
	if api.approved != "" {
		t.Fatalf("enter after failed approve resent command: %q", api.approved)
	}
}

func TestApproveConfirmCtrlCQuits(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m = sendKey(t, m, tea.KeyRunes, 'a')
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c during approve confirmation should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("ctrl+c should return tea.Quit")
	}
}

func TestRefreshDetailBlocksApproveUntilDone(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(inboxModel)
	if !m.busy {
		t.Fatal("detail refresh should mark the workbench busy")
	}
	blocked, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	if blocked.(inboxModel).mode == modeConfirmApprove {
		t.Fatal("approve confirmation opened while detail refresh was in flight")
	}
	m = drain(t, m, cmd)
	if m.busy {
		t.Fatal("detail refresh stayed busy")
	}
}

func TestApproveCancelDoesNotSendCommand(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m = sendKey(t, m, tea.KeyRunes, 'a')
	m = sendKey(t, m, tea.KeyEsc)
	if api.approved != "" {
		t.Fatalf("cancelled approve still sent: %q", api.approved)
	}
	if strings.Contains(m.View(), "确认批准") {
		t.Fatalf("confirmation should close after Esc:\n%s", m.View())
	}
}

func TestPullErrorIsShown(t *testing.T) {
	api := &fakeAPI{pullErr: errString("inbox unavailable")}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	if !strings.Contains(m.View(), "inbox unavailable") {
		t.Fatalf("missing pull error:\n%s", m.View())
	}
}

func TestDetailShowsFlowMetadataAfterRefresh(t *testing.T) {
	api := &fakeAPI{tickets: []approval.Ticket{sampleTicket()}}
	m := newInbox(context.Background(), api, "http://127.0.0.1:8080")
	m = applyInit(t, m)
	m = sendKey(t, m, tea.KeyEnter)
	view := m.View()
	for _, want := range []string{"申请人: bot-1", "模式: release", "锁定快照 head_sha: abc123"} {
		if !strings.Contains(view, want) {
			t.Fatalf("metadata missing %q:\n%s", want, view)
		}
	}
}

func confirmApprove(t *testing.T, m inboxModel) inboxModel {
	t.Helper()
	m = sendKey(t, m, tea.KeyRunes, 'a')
	return sendKey(t, m, tea.KeyEnter)
}

func sampleTicket() approval.Ticket {
	return approval.Ticket{
		FlowID: "flow-1", Repo: "acme/app", PRNumber: 12, Title: "ship it",
		HTMLURL: "https://github.com/acme/app/pull/12", LockedHeadSHA: "abc123",
		ChangedFiles: 3, Additions: 10, Deletions: 2, ChecksSummary: "passed",
		MergeMethod: "squash", Status: "pending",
	}
}

type fakeAPI struct {
	tickets    []approval.Ticket
	approved   string
	rejected   string
	reason     string
	approveErr error
	pullErr    error
}

func (f *fakeAPI) PullInbox(context.Context) (approval.Inbox, error) {
	if f.pullErr != nil {
		return approval.Inbox{}, f.pullErr
	}
	out := make([]approval.Ticket, 0, len(f.tickets))
	for _, t := range f.tickets {
		if t.Status == "" || t.Status == "pending" || t.Status == "approved" || t.Status == "settling" {
			out = append(out, t)
		}
	}
	return approval.Inbox{Tickets: out}, nil
}

func (f *fakeAPI) GetFlow(_ context.Context, flowID string) (approval.Flow, error) {
	return approval.Flow{FlowID: flowID, Status: "pending", HeadSHA: "abc123", MergeMethod: "squash", Owner: "acme", Repo: "app", PRNumber: 12, Requester: "bot-1", Mode: "release"}, nil
}

func (f *fakeAPI) Approve(_ context.Context, flowID, _ string) (approval.Flow, error) {
	if f.approveErr != nil {
		return approval.Flow{}, f.approveErr
	}
	f.approved = flowID
	f.drop(flowID)
	return approval.Flow{FlowID: flowID, Status: "executed"}, nil
}

func (f *fakeAPI) Reject(_ context.Context, flowID, reason string) (approval.Flow, error) {
	f.rejected = flowID
	f.reason = reason
	f.drop(flowID)
	return approval.Flow{FlowID: flowID, Status: "rejected", Reason: reason}, nil
}

func (f *fakeAPI) drop(flowID string) {
	kept := f.tickets[:0]
	for _, t := range f.tickets {
		if t.FlowID != flowID {
			kept = append(kept, t)
		}
	}
	f.tickets = kept
}

type errString string

func (e errString) Error() string { return string(e) }

func applyInit(t *testing.T, m inboxModel) inboxModel {
	t.Helper()
	cmd := m.Init()
	return drain(t, m, cmd)
}

func sendKey(t *testing.T, m inboxModel, typ tea.KeyType, runes ...rune) inboxModel {
	t.Helper()
	msg := tea.KeyMsg{Type: typ}
	if typ == tea.KeyRunes {
		msg.Runes = runes
	}
	next, cmd := m.Update(msg)
	return drain(t, next.(inboxModel), cmd)
}

func typeText(t *testing.T, m inboxModel, text string) inboxModel {
	t.Helper()
	for _, r := range text {
		m = sendKey(t, m, tea.KeyRunes, r)
	}
	return m
}

func drain(t *testing.T, m inboxModel, cmd tea.Cmd) inboxModel {
	t.Helper()
	for cmd != nil {
		done := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { done <- c() }(cmd)
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(80 * time.Millisecond):
			return m
		}
		if msg == nil {
			return m
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				m = drain(t, m, c)
			}
			return m
		}
		next, nextCmd := m.Update(msg)
		m = next.(inboxModel)
		cmd = nextCmd
	}
	return m
}
