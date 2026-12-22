// Package tui is the human approval inbox. Demo TUI remains in cmd/hbots/tui.
package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

type API interface {
	PullInbox(context.Context) (gateway.Inbox, error)
	GetFlow(context.Context, string) (gateway.Flow, error)
	Approve(context.Context, string, string) (gateway.Flow, error)
	Reject(context.Context, string, string) (gateway.Flow, error)
}

type inboxModel struct {
	ctx             context.Context
	api             API
	gatewayURL      string
	tickets         []gateway.Ticket
	selected, mode  int
	reason          string
	notice, errText string
	busy            bool
	reqID           int
}
type resultMsg struct {
	reqID   int
	text    string
	tickets []gateway.Ticket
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
			m.mode, m.notice, m.reason = 0, msg.text, ""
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
	if m.mode == 2 {
		switch msg.Type {
		case tea.KeyEsc:
			m.mode, m.reason = 1, ""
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
	switch msg.String() {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "up", "k":
		if m.selected > 0 {
			m.selected--
		}
	case "down", "j":
		if m.selected+1 < len(m.tickets) {
			m.selected++
		}
	case "enter":
		if m.current() != nil {
			m.mode = 1
			m.reqID++
			return m, m.refreshSelected(m.reqID)
		}
	case "esc":
		m.mode = 0
	case "a":
		return m.act(true)
	case "r":
		if t := m.current(); t != nil && t.Status == "pending" {
			m.mode, m.reason = 2, ""
		}
	}
	return m, nil
}

func (m inboxModel) act(approve bool) (tea.Model, tea.Cmd) {
	t := m.current()
	if t == nil || m.busy {
		return m, nil
	}
	if approve && t.Status != "pending" && t.Status != "approved" && t.Status != "settling" {
		return m, nil
	}
	m.busy = true
	m.reqID++
	id, reason, reqID := t.FlowID, strings.TrimSpace(m.reason), m.reqID
	return m, func() tea.Msg {
		verb, flow, err := "已驳回", gateway.Flow{}, error(nil)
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
	id, tickets := t.FlowID, append([]gateway.Ticket(nil), m.tickets...)
	return func() tea.Msg {
		flow, err := m.api.GetFlow(m.ctx, id)
		if err != nil {
			return resultMsg{reqID: reqID, err: err}
		}
		for i := range tickets {
			if tickets[i].FlowID == id {
				if flow.Status != "" {
					tickets[i].Status = flow.Status
				}
				if flow.HeadSHA != "" {
					tickets[i].LockedHeadSHA = flow.HeadSHA
				}
				if flow.MergeMethod != "" {
					tickets[i].MergeMethod = flow.MergeMethod
				}
				if flow.PRNumber != 0 {
					tickets[i].PRNumber = flow.PRNumber
				}
				if full := flow.FullName(); full != "" {
					tickets[i].Repo = full
				}
			}
		}
		return resultMsg{reqID: reqID, tickets: tickets}
	}
}
func (m inboxModel) current() *gateway.Ticket {
	if m.selected < 0 || m.selected >= len(m.tickets) {
		return nil
	}
	return &m.tickets[m.selected]
}

func dropTicket(tickets []gateway.Ticket, flowID string) []gateway.Ticket {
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
	fmt.Fprintf(&b, "HBots 审批收件箱  %s\n↑/↓ 选择  Enter 详情  a 批准  r 驳回  q 退出\n\n", m.gatewayURL)
	if m.errText != "" {
		fmt.Fprintf(&b, "错误: %s\n", m.errText)
	}
	if m.notice != "" {
		fmt.Fprintf(&b, "%s\n", m.notice)
	}
	if m.busy {
		b.WriteString("处理中…\n")
	}
	switch m.mode {
	case 2:
		fmt.Fprintf(&b, "驳回原因（回车确认，Esc 取消）:\n%s\n", m.reason)
	case 1:
		if t := m.current(); t != nil {
			fmt.Fprintf(&b, "仓库: %s\nPR: #%d %s\n链接: %s\n锁定 SHA: %s\n改动: +%d/-%d · %d files\n检查: %s\n合并方式: %s\n状态: %s\nflow_id: %s\n", t.Repo, t.PRNumber, t.Title, t.HTMLURL, t.LockedHeadSHA, t.Additions, t.Deletions, t.ChangedFiles, t.ChecksSummary, t.MergeMethod, t.Status, t.FlowID)
		}
	default:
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
	}
	return b.String()
}
