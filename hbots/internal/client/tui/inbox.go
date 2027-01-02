// Package tui is the human approval workbench. Demo TUI remains in cmd/hbots/tui.
package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
)

const (
	modeBrowse = iota
	modeConfirmApprove
	modeRejectReason
)

type API interface {
	PullInbox(context.Context) (approval.Inbox, error)
	GetFlow(context.Context, string) (approval.Flow, error)
	Approve(context.Context, string, string) (approval.Flow, error)
	Reject(context.Context, string, string) (approval.Flow, error)
}

type inboxModel struct {
	ctx             context.Context
	api             API
	gatewayURL      string
	tickets         []approval.Ticket
	selected, mode  int
	reason          string
	notice, errText string
	busy            bool
	reqID           int
}
type resultMsg struct {
	reqID   int
	text    string
	tickets []approval.Ticket
	warning string
	err     error
	actedID string
}

func Run(ctx context.Context, api API, gatewayURL string) error {
	_, err := tea.NewProgram(newInbox(ctx, api, gatewayURL), tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	return err
}
func newInbox(ctx context.Context, api API, gatewayURL string) inboxModel {
	return inboxModel{ctx: ctx, api: api, gatewayURL: gatewayURL, reqID: 1}
}
func (m inboxModel) Init() tea.Cmd { return m.pull(m.reqID) }

func (m inboxModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case resultMsg:
		if msg.reqID != m.reqID {
			return m, nil
		}
		m.busy = false
		if msg.text != "" {
			m.mode, m.notice, m.reason = modeBrowse, msg.text, ""
		}
		if msg.err != nil {
			if msg.text != "" {
				m.notice = msg.text + "，但刷新列表失败：" + msg.err.Error()
				m.errText = msg.err.Error()
				m.tickets = dropTicket(m.tickets, msg.actedID)
				if m.selected >= len(m.tickets) {
					m.selected = max(0, len(m.tickets)-1)
				}
			} else {
				m.mode, m.reason = modeBrowse, ""
				m.errText, m.notice = msg.err.Error(), ""
			}
			return m, nil
		}
		m.errText, m.tickets = msg.warning, msg.tickets
		if m.selected >= len(m.tickets) {
			m.selected = max(0, len(m.tickets)-1)
		}
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m inboxModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	if m.mode == modeRejectReason {
		return m.handleReasonKey(msg)
	}
	if m.mode == modeConfirmApprove {
		switch msg.Type {
		case tea.KeyEsc:
			m.mode = modeBrowse
		case tea.KeyEnter:
			return m.act(true)
		case tea.KeyRunes:
			if len(msg.Runes) == 1 && (msg.Runes[0] == 'y' || msg.Runes[0] == 'Y') {
				return m.act(true)
			}
		}
		return m, nil
	}
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "up", "k":
		if m.selected > 0 {
			m.selected--
		}
	case "down", "j":
		if m.selected+1 < len(m.tickets) {
			m.selected++
		}
	case "enter", "R":
		if msg.String() == "R" || m.current() == nil {
			return m.reload()
		}
		return m.refreshDetail()
	case "a":
		if t := m.current(); t != nil && canApprove(t.Status) && !m.busy {
			m.mode, m.notice = modeConfirmApprove, ""
		}
	case "r":
		if t := m.current(); t != nil && t.Status == "pending" && !m.busy {
			m.mode, m.reason, m.notice = modeRejectReason, "", ""
		}
	}
	return m, nil
}

func (m inboxModel) handleReasonKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.mode, m.reason = modeBrowse, ""
	case tea.KeyEnter:
		return m.act(false)
	case tea.KeyBackspace:
		if r := []rune(m.reason); len(r) > 0 {
			m.reason = string(r[:len(r)-1])
		}
	case tea.KeyRunes, tea.KeySpace:
		m.reason += string(msg.Runes)
		if msg.Type == tea.KeySpace {
			m.reason += " "
		}
	}
	return m, nil
}

func (m inboxModel) act(approve bool) (tea.Model, tea.Cmd) {
	t := m.current()
	if t == nil || m.busy {
		return m, nil
	}
	if approve && !canApprove(t.Status) {
		return m, nil
	}
	if !approve && t.Status != "pending" {
		return m, nil
	}
	m.busy = true
	m.reqID++
	id, reason, reqID := t.FlowID, strings.TrimSpace(m.reason), m.reqID
	return m, func() tea.Msg {
		verb, flow, err := "已驳回", approval.Flow{}, error(nil)
		if approve {
			verb = "已批准"
			flow, err = m.api.Approve(m.ctx, id, "")
		} else {
			flow, err = m.api.Reject(m.ctx, id, reason)
		}
		if err != nil {
			return resultMsg{reqID: reqID, err: err}
		}
		text := fmt.Sprintf("%s %s → %s", verb, flow.FlowID, flow.Status)
		inbox, pullErr := m.api.PullInbox(m.ctx)
		if pullErr != nil {
			return resultMsg{reqID: reqID, text: text, err: pullErr, actedID: id}
		}
		return resultMsg{reqID: reqID, text: text, tickets: inbox.Tickets, warning: inbox.Warning}
	}
}

func (m inboxModel) reload() (tea.Model, tea.Cmd) {
	if m.busy {
		return m, nil
	}
	m.busy = true
	m.reqID++
	return m, m.pull(m.reqID)
}

func (m inboxModel) refreshDetail() (tea.Model, tea.Cmd) {
	if m.current() == nil || m.busy {
		return m, nil
	}
	m.busy = true
	m.reqID++
	return m, m.refreshSelected(m.reqID)
}

func (m inboxModel) pull(reqID int) tea.Cmd {
	return func() tea.Msg {
		inbox, err := m.api.PullInbox(m.ctx)
		return resultMsg{reqID: reqID, tickets: inbox.Tickets, warning: inbox.Warning, err: err}
	}
}
func (m inboxModel) refreshSelected(reqID int) tea.Cmd {
	t := m.current()
	if t == nil {
		return nil
	}
	id, tickets := t.FlowID, append([]approval.Ticket(nil), m.tickets...)
	return func() tea.Msg {
		flow, err := m.api.GetFlow(m.ctx, id)
		if err != nil {
			return resultMsg{reqID: reqID, err: err}
		}
		for i := range tickets {
			if tickets[i].FlowID == id {
				tickets[i] = approval.ApplyFlow(tickets[i], flow)
			}
		}
		return resultMsg{reqID: reqID, tickets: tickets}
	}
}
func (m inboxModel) current() *approval.Ticket {
	if m.selected < 0 || m.selected >= len(m.tickets) {
		return nil
	}
	return &m.tickets[m.selected]
}

func canApprove(status string) bool {
	return status == "pending" || status == "approved" || status == "settling"
}

func dropTicket(tickets []approval.Ticket, flowID string) []approval.Ticket {
	if flowID == "" {
		return tickets
	}
	kept := tickets[:0]
	for _, t := range tickets {
		if t.FlowID != flowID {
			kept = append(kept, t)
		}
	}
	return kept
}

func (m inboxModel) View() string {
	var b strings.Builder
	fmt.Fprintf(&b, "HBots 审批工作台  %s\n↑/↓ 选择  a 批准  r 驳回  R 刷新  q 退出\n\n", m.gatewayURL)
	if m.errText != "" {
		fmt.Fprintf(&b, "错误: %s\n", m.errText)
	}
	if m.notice != "" {
		fmt.Fprintf(&b, "%s\n", m.notice)
	}
	if m.busy {
		b.WriteString("处理中…\n")
	}
	fmt.Fprintf(&b, "待审工单 (%d)\n", len(m.tickets))
	if len(m.tickets) == 0 {
		b.WriteString("暂无待审批工单\n")
	}
	for i, t := range m.tickets {
		cursor := "  "
		if i == m.selected {
			cursor = "> "
		}
		fmt.Fprintf(&b, "%s%s  #%d  %s  [%s]\n", cursor, t.Repo, t.PRNumber, t.Title, t.Status)
	}
	if t := m.current(); t != nil {
		b.WriteString("\n详情\n")
		fmt.Fprintf(&b, "工单: %s\n状态: %s\n仓库: %s\nPR: #%d %s\n链接: %s\n锁定快照 head_sha: %s\n改动: +%d/-%d · %d files\n检查: %s\n合并方式: %s\n",
			ticketLabel(*t), t.Status, t.Repo, t.PRNumber, t.Title, t.HTMLURL, t.LockedHeadSHA, t.Additions, t.Deletions, t.ChangedFiles, dash(t.ChecksSummary), t.MergeMethod)
		if t.Requester != "" {
			fmt.Fprintf(&b, "申请人: %s\n", t.Requester)
		}
		if t.Approver != "" {
			fmt.Fprintf(&b, "审批人: %s\n", t.Approver)
		}
		if t.Mode != "" {
			fmt.Fprintf(&b, "模式: %s\n", t.Mode)
		}
	}
	switch m.mode {
	case modeConfirmApprove:
		if t := m.current(); t != nil {
			fmt.Fprintf(&b, "\n确认批准 %s #%d（锁定 SHA %s）？回车或 y 确认，Esc 取消\n", t.Repo, t.PRNumber, t.LockedHeadSHA)
		}
	case modeRejectReason:
		fmt.Fprintf(&b, "\n驳回原因（回车确认，Esc 取消）:\n%s\n", m.reason)
	}
	return b.String()
}

func ticketLabel(t approval.Ticket) string {
	if t.FlowID != "" {
		return t.FlowID
	}
	return t.MessageID
}

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
