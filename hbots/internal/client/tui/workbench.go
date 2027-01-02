package tui

import (
	"context"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
)

// 审批工作台标签页索引常量。
const (
	tabTickets = iota
	tabInbox
)

// 审批工作台视图交互模式常量。
const (
	modeBrowse = iota
	modeConfirmApprove
	modeRejectReason
)

// LocalDaemonControl 通过 daemon.sock 控制本机守护进程并支持后台拉起。
type LocalDaemonControl struct {
	SocketPath, StatePath, ScopeKey string
	SpawnOpts                       daemon.SpawnOptions
}

// Status 查询本机通知守护进程当前状态与游标位置。
func (d *LocalDaemonControl) Status(ctx context.Context) (daemon.ServiceStatus, error) {
	return daemon.Probe(ctx, d.SocketPath, d.StatePath, d.ScopeKey)
}

// Start 在后台拉起本机通知守护进程。
func (d *LocalDaemonControl) Start(ctx context.Context) (daemon.ServiceStatus, error) {
	return daemon.Spawn(ctx, d.SpawnOpts)
}

// Stop 通过控制套接字停止本机通知守护进程。
func (d *LocalDaemonControl) Stop(ctx context.Context) error { return daemon.Stop(ctx, d.SocketPath) }

// Test 向本机通知守护进程发送一条测试通知请求。
func (d *LocalDaemonControl) Test(ctx context.Context) (daemon.TestResult, error) {
	return daemon.SendTest(ctx, d.SocketPath, daemon.TestRequest{})
}

// WorkbenchOptions 配置审批工作台 TUI 运行参数。
type WorkbenchOptions struct {
	ServerURL    string
	API          WorkbenchAPI
	Daemon       DaemonControl
	PollInterval time.Duration
}

// WorkbenchModel 是 `hbots client tui` 审批工作台的 Bubble Tea 状态机。
type WorkbenchModel struct {
	ctx                            context.Context
	api                            WorkbenchAPI
	daemon                         DaemonControl
	serverURL                      string
	pollInterval                   time.Duration
	tab, mode, selTicket, selInbox int
	tickets                        []Ticket
	inbox                          []daemon.InboxItem
	reason, notice, errText        string
	asyncNotice                    bool
	daemonStatus                   daemon.ServiceStatus
	daemonNotice, daemonErr        string
	daemonErrFromAction            bool
	daemonLoaded, busy, daemonBusy bool
	reqID                          int
	daemonGen                      uint64
}

// 审批工作台内部异步消息类型定义。
type (
	wbDataMsg struct {
		reqID              int
		tickets            []Ticket
		inbox              []daemon.InboxItem
		ticketsOK, inboxOK bool
		notice, actedID    string
		asyncNotice        bool
		err                error
	}
	wbDetailMsg struct {
		reqID  int
		ticket Ticket
		err    error
	}
	wbDaemonMsg struct {
		gen               uint64
		status            daemon.ServiceStatus
		hasStatus, isPoll bool
		notice            string
		err               error
	}
	wbTickMsg struct{}
)

// RunWorkbench 启动审批工作台 Bubble Tea 程序直到用户退出或 ctx 取消。
func RunWorkbench(ctx context.Context, opts WorkbenchOptions) error {
	_, err := tea.NewProgram(NewWorkbench(ctx, opts), tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	return err
}

// NewWorkbench 构造完成初始化的 [WorkbenchModel]。
func NewWorkbench(ctx context.Context, opts WorkbenchOptions) WorkbenchModel {
	if ctx == nil {
		ctx = context.Background()
	}
	return WorkbenchModel{ctx: ctx, api: opts.API, daemon: opts.Daemon, serverURL: opts.ServerURL, pollInterval: opts.PollInterval, busy: true, reqID: 1, daemonGen: 1}
}

// Init 触发初始数据拉取与可选的守护进程状态探测定时器。
func (m WorkbenchModel) Init() tea.Cmd {
	cmds := []tea.Cmd{m.pullAllCmd(m.reqID)}
	if m.daemon != nil {
		cmds = append(cmds, m.probeDaemonCmd(m.daemonGen, true))
		if m.pollInterval > 0 {
			cmds = append(cmds, tickDaemon(m.pollInterval))
		}
	}
	return tea.Batch(cmds...)
}

// Update 处理工单、详情、守护进程状态、定时刷新与键盘输入消息。
func (m WorkbenchModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case wbDataMsg:
		if msg.reqID != m.reqID {
			return m, nil
		}
		m.busy = false
		if msg.ticketsOK {
			m.tickets = msg.tickets
		} else if msg.actedID != "" {
			m.tickets = slices.DeleteFunc(slices.Clone(m.tickets), func(t Ticket) bool { return t.ID == msg.actedID })
		}
		if msg.inboxOK {
			m.inbox = msg.inbox
		}
		m.selTicket, m.selInbox = clampIdx(m.selTicket, len(m.tickets)), clampIdx(m.selInbox, len(m.inbox))
		if msg.notice != "" {
			m.mode, m.reason, m.notice, m.asyncNotice = modeBrowse, "", msg.notice, msg.asyncNotice
		} else if m.asyncNotice && msg.ticketsOK && msg.err == nil {
			m.notice, m.asyncNotice = "", false
		}
		if msg.err != nil {
			m.errText = msg.err.Error()
			if msg.notice == "" {
				m.mode, m.reason, m.notice, m.asyncNotice = modeBrowse, "", "", false
			}
		} else {
			m.errText = ""
		}
	case wbDetailMsg:
		if msg.reqID != m.reqID {
			return m, nil
		}
		m.busy = false
		if msg.err != nil {
			m.errText = msg.err.Error()
			return m, nil
		}
		m.errText = ""
		for i := range m.tickets {
			if m.tickets[i].ID == msg.ticket.ID {
				m.tickets[i] = msg.ticket
			}
		}
	case wbDaemonMsg:
		if msg.gen < m.daemonGen {
			return m, nil
		}
		if !msg.isPoll {
			m.daemonBusy = false
			if msg.hasStatus {
				m.daemonStatus, m.daemonLoaded = msg.status, true
			}
			m.daemonNotice = msg.notice
			if msg.err != nil {
				m.daemonErr = msg.err.Error()
				m.daemonErrFromAction = true
			} else {
				m.daemonErr = ""
				m.daemonErrFromAction = false
			}
		} else {
			if msg.hasStatus {
				m.daemonStatus, m.daemonLoaded = msg.status, true
				if msg.err == nil && !m.daemonErrFromAction {
					m.daemonErr = ""
				}
			}
			if msg.err != nil {
				m.daemonLoaded = true
				if !m.daemonErrFromAction {
					m.daemonErr = msg.err.Error()
				}
			}
		}
	case wbTickMsg:
		if m.daemon != nil && m.pollInterval > 0 {
			if m.daemonBusy {
				return m, tickDaemon(m.pollInterval)
			}
			m.daemonGen++
			return m, tea.Batch(m.probeDaemonCmd(m.daemonGen, true), tickDaemon(m.pollInterval))
		}
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

// handleKey 处理工作台浏览与审批确认模式下的键盘事件。
func (m WorkbenchModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	if m.mode == modeRejectReason {
		return m.handleRejectKey(msg)
	}
	if m.mode == modeConfirmApprove {
		if msg.Type == tea.KeyEsc {
			m.mode = modeBrowse
		} else if msg.Type == tea.KeyEnter || (msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && (msg.Runes[0] == 'y' || msg.Runes[0] == 'Y')) {
			return m.submitDecision(true)
		}
		return m, nil
	}
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "tab":
		m.tab = 1 - m.tab
	case "1":
		m.tab = tabTickets
	case "2":
		m.tab = tabInbox
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "r":
		return m.refreshAll()
	case "enter":
		if m.tab == tabTickets && m.currentTicket() != nil {
			return m.fetchDetail()
		}
		return m.refreshAll()
	case "a":
		if t := m.currentTicket(); m.tab == tabTickets && t != nil && t.Status == "pending" && !m.busy {
			m.mode, m.notice, m.asyncNotice, m.errText = modeConfirmApprove, "", false, ""
		}
	case "x":
		if t := m.currentTicket(); m.tab == tabTickets && t != nil && t.Status == "pending" && !m.busy {
			m.mode, m.reason, m.notice, m.asyncNotice, m.errText = modeRejectReason, "", "", false, ""
		}
	case "s":
		return m.controlDaemon("start")
	case "S":
		return m.controlDaemon("stop")
	case "t":
		return m.controlDaemon("test")
	}
	return m, nil
}

// handleRejectKey 处理驳回原因输入模式下的键盘事件。
func (m WorkbenchModel) handleRejectKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.mode, m.reason = modeBrowse, ""
	case tea.KeyEnter:
		return m.submitDecision(false)
	case tea.KeyBackspace:
		if r := []rune(m.reason); len(r) > 0 {
			m.reason = string(r[:len(r)-1])
		}
	case tea.KeySpace:
		m.reason += " "
	case tea.KeyRunes:
		m.reason += string(msg.Runes)
	}
	return m, nil
}

// move 在当前激活标签页内移动选中项下标。
func (m *WorkbenchModel) move(delta int) {
	if m.tab == tabTickets {
		m.selTicket = clampIdx(m.selTicket+delta, len(m.tickets))
	} else {
		m.selInbox = clampIdx(m.selInbox+delta, len(m.inbox))
	}
}

// currentTicket 返回当前选中工单的指针；越界时返回 nil。
func (m WorkbenchModel) currentTicket() *Ticket {
	if m.selTicket < 0 || m.selTicket >= len(m.tickets) {
		return nil
	}
	return &m.tickets[m.selTicket]
}

// refreshAll 刷新工单、通知收件箱及本机守护进程状态。
func (m WorkbenchModel) refreshAll() (tea.Model, tea.Cmd) {
	if m.busy {
		return m, nil
	}
	m.busy, m.reqID = true, m.reqID+1
	cmds := []tea.Cmd{m.pullAllCmd(m.reqID)}
	if m.daemon != nil && !m.daemonBusy {
		m.daemonGen++
		cmds = append(cmds, m.probeDaemonCmd(m.daemonGen, true))
	}
	return m, tea.Batch(cmds...)
}

// fetchDetail 异步拉取当前选中工单的最新详情。
func (m WorkbenchModel) fetchDetail() (tea.Model, tea.Cmd) {
	t := m.currentTicket()
	if t == nil || m.busy || m.api == nil {
		return m, nil
	}
	m.busy, m.reqID = true, m.reqID+1
	id, reqID := t.ID, m.reqID
	return m, func() tea.Msg {
		got, err := m.api.GetTicket(m.ctx, id)
		return wbDetailMsg{reqID: reqID, ticket: got, err: err}
	}
}

// submitDecision 异步提交工单批准或驳回决策并处理同步/异步响应。
func (m WorkbenchModel) submitDecision(approve bool) (tea.Model, tea.Cmd) {
	t := m.currentTicket()
	if t == nil || m.busy || t.Status != "pending" || m.api == nil {
		return m, nil
	}
	m.busy, m.reqID = true, m.reqID+1
	id, reason, reqID := t.ID, strings.TrimSpace(m.reason), m.reqID
	return m, func() tea.Msg {
		verb, res, err := "已驳回", Ticket{}, error(nil)
		if approve {
			verb = "已批准"
			res, err = m.api.ApproveTicket(m.ctx, id, "")
		} else {
			res, err = m.api.RejectTicket(m.ctx, id, reason)
		}
		if err != nil {
			var asyncErr *AsyncCommandError
			if errors.As(err, &asyncErr) {
				tickets, tErr := m.api.ListPendingTickets(m.ctx)
				inbox, iErr := m.api.ListInbox(m.ctx)
				return wbDataMsg{
					reqID: reqID, tickets: tickets, ticketsOK: tErr == nil, inbox: inbox, inboxOK: iErr == nil,
					notice:      formatAsyncDecisionNotice(id, asyncErr.Status, asyncErr.RunID),
					asyncNotice: true,
					err:         joinErrors(tErr, iErr),
				}
			}
			return wbDataMsg{reqID: reqID, err: err}
		}
		resStatus := strings.ToLower(strings.TrimSpace(res.Status))
		if resStatus == "" || resStatus == "pending" || resStatus == "running" || resStatus == "waiting" {
			tickets, tErr := m.api.ListPendingTickets(m.ctx)
			inbox, iErr := m.api.ListInbox(m.ctx)
			return wbDataMsg{
				reqID: reqID, tickets: tickets, ticketsOK: tErr == nil, inbox: inbox, inboxOK: iErr == nil,
				notice:      formatAsyncDecisionNotice(cmp.Or(res.ID, id), cmp.Or(resStatus, "pending"), ""),
				asyncNotice: true,
				err:         joinErrors(tErr, iErr),
			}
		}
		tickets, tErr := m.api.ListPendingTickets(m.ctx)
		inbox, iErr := m.api.ListInbox(m.ctx)
		return wbDataMsg{
			reqID: reqID, tickets: tickets, ticketsOK: tErr == nil, inbox: inbox, inboxOK: iErr == nil,
			notice: fmt.Sprintf("%s工单 %s → %s", verb, cmp.Or(res.ID, id), res.Status), actedID: id, err: joinErrors(tErr, iErr),
		}
	}
}

// formatAsyncDecisionNotice 格式化异步审批请求已提交的提示文案。
func formatAsyncDecisionNotice(id, status, runID string) string {
	meta := fmt.Sprintf("status=%s", cmp.Or(strings.TrimSpace(status), "pending"))
	if runID = strings.TrimSpace(runID); runID != "" {
		meta = fmt.Sprintf("run_id=%s，%s", runID, meta)
	}
	return fmt.Sprintf("工单 %s：审批请求已提交，正在后台异步执行，请按 r 刷新查看最终结果（%s）", id, meta)
}

// pullAllCmd 生成同时拉取待审工单与通知收件箱的异步命令。
func (m WorkbenchModel) pullAllCmd(reqID int) tea.Cmd {
	return func() tea.Msg {
		if m.api == nil {
			return wbDataMsg{reqID: reqID, err: fmt.Errorf("缺少服务端客户端")}
		}
		tickets, tErr := m.api.ListPendingTickets(m.ctx)
		inbox, iErr := m.api.ListInbox(m.ctx)
		return wbDataMsg{reqID: reqID, tickets: tickets, ticketsOK: tErr == nil, inbox: inbox, inboxOK: iErr == nil, err: joinErrors(tErr, iErr)}
	}
}

// probeDaemonCmd 生成探测本机通知守护进程状态的异步命令。
func (m WorkbenchModel) probeDaemonCmd(gen uint64, isPoll bool) tea.Cmd {
	return func() tea.Msg {
		st, err := m.daemon.Status(m.ctx)
		return wbDaemonMsg{gen: gen, status: st, hasStatus: err == nil, err: err, isPoll: isPoll}
	}
}

// controlDaemon 异步执行守护进程启停或测试通知命令。
func (m WorkbenchModel) controlDaemon(action string) (tea.Model, tea.Cmd) {
	if m.daemon == nil || m.daemonBusy {
		return m, nil
	}
	m.daemonBusy = true
	m.daemonErr = ""
	m.daemonErrFromAction = false
	m.daemonGen++
	gen := m.daemonGen
	return m, func() tea.Msg {
		switch action {
		case "start":
			st, err := m.daemon.Start(m.ctx)
			if errors.Is(err, localipc.ErrAlreadyRunning) {
				cur, pErr := m.daemon.Status(m.ctx)
				return wbDaemonMsg{gen: gen, status: cur, hasStatus: pErr == nil, notice: "通知守护进程已在运行"}
			}
			if err != nil {
				return wbDaemonMsg{gen: gen, err: fmt.Errorf("启动守护进程失败: %w", err)}
			}
			return wbDaemonMsg{gen: gen, status: st, hasStatus: true, notice: fmt.Sprintf("后台守护进程已启动（PID %d）", st.PID)}
		case "stop":
			err := m.daemon.Stop(m.ctx)
			cur, pErr := m.daemon.Status(m.ctx)
			if errors.Is(err, localipc.ErrNotRunning) {
				return wbDaemonMsg{gen: gen, status: cur, hasStatus: pErr == nil, notice: "通知守护进程未运行"}
			}
			if err != nil {
				return wbDaemonMsg{gen: gen, err: fmt.Errorf("停止守护进程失败: %w", err)}
			}
			return wbDaemonMsg{gen: gen, status: cur, hasStatus: pErr == nil, notice: "后台守护进程已停止"}
		default:
			res, err := m.daemon.Test(m.ctx)
			if errors.Is(err, localipc.ErrNotRunning) {
				cur, pErr := m.daemon.Status(m.ctx)
				return wbDaemonMsg{gen: gen, status: cur, hasStatus: pErr == nil, err: fmt.Errorf("通知守护进程未运行，请先按 s 启动")}
			}
			if err != nil {
				return wbDaemonMsg{gen: gen, err: fmt.Errorf("发送测试弹窗失败: %w", err)}
			}
			return wbDaemonMsg{gen: gen, notice: fmt.Sprintf("已发送测试弹窗：%s", res.Title)}
		}
	}
}

// View 渲染审批工作台完整终端界面。
func (m WorkbenchModel) View() string {
	var b strings.Builder
	fmt.Fprintf(&b, "HBots 审批工作台  %s\n%s\nTab 切换  j/k 选择  Enter 详情  a 批准  x 驳回  r 刷新  s 启动/S 停止/t 测试Daemon  q 退出\n\n", m.serverURL, m.renderDaemonBar())
	if m.errText != "" {
		fmt.Fprintf(&b, "错误: %s\n", m.errText)
	}
	if m.notice != "" {
		fmt.Fprintf(&b, "状态: %s\n", m.notice)
	}
	if m.busy || m.daemonBusy {
		b.WriteString("处理中…\n")
	}
	if m.tab == tabTickets {
		fmt.Fprintf(&b, "[待审工单 (%d)]   通知收件箱 (%d)\n", len(m.tickets), len(m.inbox))
		m.renderTickets(&b)
	} else {
		fmt.Fprintf(&b, "待审工单 (%d)   [通知收件箱 (%d)]\n", len(m.tickets), len(m.inbox))
		m.renderInbox(&b)
	}
	if t := m.currentTicket(); t != nil {
		switch m.mode {
		case modeConfirmApprove:
			fmt.Fprintf(&b, "\n确认批准工单 %s（%s）？按 y 或 Enter 确认，Esc 取消\n", t.ID, dash(t.Summary))
		case modeRejectReason:
			fmt.Fprintf(&b, "\n驳回工单 %s 原因（Enter 提交，Esc 取消）:\n%s\n", t.ID, m.reason)
		}
	}
	return b.String()
}

// renderDaemonBar 渲染顶部通知守护进程状态栏。
func (m WorkbenchModel) renderDaemonBar() string {
	if m.daemon == nil {
		return "Daemon: 未配置"
	}
	var base string
	switch {
	case !m.daemonLoaded && m.daemonErr == "":
		base = "Daemon: 检查中…"
	case m.daemonStatus.State == "running":
		poll := "-"
		if !m.daemonStatus.LastPollAt.IsZero() {
			poll = m.daemonStatus.LastPollAt.Local().Format("15:04:05")
		}
		base = fmt.Sprintf("Daemon: 运行中 | PID %d | 游标 %d | 上次轮询 %s", m.daemonStatus.PID, m.daemonStatus.Cursor, poll)
		if m.daemonStatus.LastError != "" {
			base += " | 错误: " + m.daemonStatus.LastError
		}
	case m.daemonStatus.State != "":
		base = fmt.Sprintf("Daemon: 未运行 | 游标 %d", m.daemonStatus.Cursor)
	case m.daemonErr != "":
		base = "Daemon: 状态异常"
	default:
		base = fmt.Sprintf("Daemon: 未运行 | 游标 %d", m.daemonStatus.Cursor)
	}
	if m.daemonErr != "" {
		base += " | 异常: " + m.daemonErr
	} else if m.daemonNotice != "" {
		base += " | " + m.daemonNotice
	}
	return base
}

// renderTickets 渲染待审工单列表与当前选中工单详情。
func (m WorkbenchModel) renderTickets(b *strings.Builder) {
	if len(m.tickets) == 0 {
		b.WriteString("暂无待审工单\n")
		return
	}
	for i, t := range m.tickets {
		cur := "  "
		if i == m.selTicket {
			cur = "> "
		}
		fmt.Fprintf(b, "%s%s  [%s]  %s  (角色: %s)\n", cur, t.ID, dash(t.Status), dash(t.Summary), dash(t.ApproverRole))
	}
	if t := m.currentTicket(); t != nil {
		fmt.Fprintf(b, "\n工单详情\nID: %s\n状态: %s\n审批角色: %s\n摘要: %s\n", t.ID, dash(t.Status), dash(t.ApproverRole), dash(t.Summary))
		if t.DecidedBy != "" {
			fmt.Fprintf(b, "审批人: %s\n", t.DecidedBy)
		}
		if t.DecisionNote != "" {
			fmt.Fprintf(b, "审批备注: %s\n", t.DecisionNote)
		}
		writeMapSection(b, "快照", t.Snapshot)
	}
}

// renderInbox 渲染通知收件箱列表与当前选中通知详情。
func (m WorkbenchModel) renderInbox(b *strings.Builder) {
	if len(m.inbox) == 0 {
		b.WriteString("暂无通知消息\n")
		return
	}
	for i, item := range m.inbox {
		cur, state := "  ", "未读"
		if i == m.selInbox {
			cur = "> "
		}
		if item.Read {
			state = "已读"
		}
		title, _ := daemon.FormatInboxItem(item)
		fmt.Fprintf(b, "%s#%d  [%s]  %s  (%s)\n", cur, item.Seq, dash(item.Kind), title, state)
	}
	if m.selInbox >= 0 && m.selInbox < len(m.inbox) {
		item := m.inbox[m.selInbox]
		title, body := daemon.FormatInboxItem(item)
		state := "未读"
		if item.Read {
			state = "已读"
		}
		fmt.Fprintf(b, "\n通知详情\n序号: #%d\n类型: %s\n状态: %s\n目标: %s\n标题: %s\n内容: %s\n",
			item.Seq, dash(item.Kind), state, dash(cmp.Or(item.To, item.UserID, item.Role)), title, body)
		writeMapSection(b, "载荷", item.Payload)
	}
}

// writeMapSection 按键名排序渲染映射字段为缩进明细块。
func writeMapSection(b *strings.Builder, label string, data map[string]any) {
	if len(data) == 0 {
		return
	}
	fmt.Fprintf(b, "%s:\n", label)
	for _, k := range slices.Sorted(maps.Keys(data)) {
		v := data[k]
		val := "-"
		switch x := v.(type) {
		case string:
			val = x
		case nil:
		default:
			if raw, err := json.Marshal(x); err == nil {
				val = string(raw)
			} else {
				val = fmt.Sprint(v)
			}
		}
		fmt.Fprintf(b, "  %s: %s\n", k, val)
	}
}

// clampIdx 将下标限制在 [0, n-1] 区间内。
func clampIdx(idx, n int) int {
	if n <= 0 {
		return 0
	}
	return max(0, min(idx, n-1))
}

// joinErrors 使用中文分号拼接多个非空错误文案。
func joinErrors(errs ...error) error {
	var parts []string
	for _, err := range errs {
		if err != nil {
			parts = append(parts, err.Error())
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return errors.New(strings.Join(parts, "；"))
}

// tickDaemon 生成周期性探测守护进程状态的定时命令。
func tickDaemon(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return wbTickMsg{} })
}

// dash 在字符串为空白时返回占位符 "-"。
func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}


