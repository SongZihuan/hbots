package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
)

// 审批工作台视图交互模式常量。
const (
	modeBrowse = iota
	modeConfirmApprove
	modeRejectReason
)

// API 定义轻量级 PR 审批收件箱 TUI 所需的后端操作接口。
type API interface {
	PullInbox(context.Context) (approval.Inbox, error)
	GetFlow(context.Context, string) (approval.Flow, error)
	Approve(context.Context, string, string) (approval.Flow, error)
	Reject(context.Context, string, string) (approval.Flow, error)
}

// inboxModel 是轻量级 PR 审批收件箱的 Bubble Tea 状态机。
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
// resultMsg 承载收件箱异步拉取或审批操作的结果消息。
type resultMsg struct {
	reqID   int
	text    string
	tickets []approval.Ticket
	warning string
	err     error
	actedID string
}

// Run 启动轻量级 PR 审批收件箱 TUI 主循环。
func Run(ctx context.Context, api API, gatewayURL string) error {
	_, err := tea.NewProgram(newInbox(ctx, api, gatewayURL), tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	return err
}
// newInbox 构造初始化后的轻量级审批收件箱状态模型。
func newInbox(ctx context.Context, api API, gatewayURL string) inboxModel {
	return inboxModel{ctx: ctx, api: api, gatewayURL: gatewayURL, reqID: 1}
}
// Init 返回首次拉取待审批工单的初始化命令。
func (m inboxModel) Init() tea.Cmd { return m.pull(m.reqID) }

// Update 处理异步结果与键盘输入消息。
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

// handleKey 处理浏览与确认模式下的键盘事件。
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

// handleReasonKey 处理驳回原因输入模式下的键盘事件。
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

// act 异步提交对当前选中工单的批准或驳回操作并刷新列表。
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

// reload 触发全量刷新待审批工单列表。
func (m inboxModel) reload() (tea.Model, tea.Cmd) {
	if m.busy {
		return m, nil
	}
	m.busy = true
	m.reqID++
	return m, m.pull(m.reqID)
}

// refreshDetail 刷新当前选中工单的权威审批流状态。
func (m inboxModel) refreshDetail() (tea.Model, tea.Cmd) {
	if m.current() == nil || m.busy {
		return m, nil
	}
	m.busy = true
	m.reqID++
	return m, m.refreshSelected(m.reqID)
}

// pull 生成异步拉取待审批收件箱的 Bubble Tea 命令。
func (m inboxModel) pull(reqID int) tea.Cmd {
	return func() tea.Msg {
		inbox, err := m.api.PullInbox(m.ctx)
		return resultMsg{reqID: reqID, tickets: inbox.Tickets, warning: inbox.Warning, err: err}
	}
}
// refreshSelected 生成刷新当前选中工单权威状态的异步命令。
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
// current 返回当前选中工单的指针；越界时返回 nil。
func (m inboxModel) current() *approval.Ticket {
	if m.selected < 0 || m.selected >= len(m.tickets) {
		return nil
	}
	return &m.tickets[m.selected]
}

// canApprove 报告工单状态是否允许执行批准操作。
func canApprove(status string) bool {
	return status == "pending" || status == "approved" || status == "settling"
}

// dropTicket 从列表中移除指定 flowID 对应的工单。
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

// View 渲染轻量级 PR 审批收件箱界面文本。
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

// ticketLabel 返回用于展示的工单标识，优先使用 FlowID。
func ticketLabel(t approval.Ticket) string {
	if t.FlowID != "" {
		return t.FlowID
	}
	return t.MessageID
}

// dash 在字符串为空白时返回占位符 "-"。
func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
