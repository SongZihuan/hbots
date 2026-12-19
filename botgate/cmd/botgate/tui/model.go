package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/guide"
	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/internal/demo"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

const hintVisibleRows = 5

type focusArea int

const (
	focusInput focusArea = iota
	focusHints
)

// Config configures the interactive Bubble Tea TUI.
type Config struct {
	BuildRootCmd      func(hooks *ExecHooks) *cobra.Command
	DefaultDir        string
	DefaultServerURL  string
	DefaultGatewayURL string
	Course            *guide.Course
}

type keyMap struct {
	Execute     key.Binding
	Complete    key.Binding
	ToggleGuide key.Binding
	FillGuide   key.Binding
	PrevStep    key.Binding
	NextStep    key.Binding
	NextChapter key.Binding
	ScrollUp    key.Binding
	ScrollDown  key.Binding
	PrevBlock   key.Binding
	NextBlock   key.Binding
	PageUp      key.Binding
	PageDown    key.Binding
	Bottom      key.Binding
	ToggleLogs  key.Binding
	ToggleRaw   key.Binding
	Quit        key.Binding
}

func defaultKeyMap() keyMap {
	return keyMap{
		Execute:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "run")),
		Complete:    key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "complete")),
		ToggleGuide: key.NewBinding(key.WithKeys("ctrl+g"), key.WithHelp("ctrl+g", "guide")),
		FillGuide:   key.NewBinding(key.WithKeys("ctrl+f"), key.WithHelp("ctrl+f", "fill")),
		PrevStep:    key.NewBinding(key.WithKeys("ctrl+p"), key.WithHelp("ctrl+p/n", "step")),
		NextStep:    key.NewBinding(key.WithKeys("ctrl+n")),
		NextChapter: key.NewBinding(key.WithKeys("ctrl+]"), key.WithHelp("ctrl+]", "ch")),
		ScrollUp:    key.NewBinding(key.WithKeys("shift+up"), key.WithHelp("shift+↑/↓", "line")),
		ScrollDown:  key.NewBinding(key.WithKeys("shift+down")),
		PrevBlock:   key.NewBinding(key.WithKeys("shift+left"), key.WithHelp("shift+←/→", "block")),
		NextBlock:   key.NewBinding(key.WithKeys("shift+right")),
		PageUp:      key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup/dn", "page")),
		PageDown:    key.NewBinding(key.WithKeys("pgdown")),
		Bottom:      key.NewBinding(key.WithKeys("ctrl+b"), key.WithHelp("ctrl+b", "bottom")),
		ToggleLogs:  key.NewBinding(key.WithKeys("ctrl+l"), key.WithHelp("ctrl+l", "logs")),
		ToggleRaw:   key.NewBinding(key.WithKeys("ctrl+r"), key.WithHelp("ctrl+r", "raw")),
		Quit:        key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
	}
}

func (k keyMap) ShortHelp() []key.Binding {
	return []key.Binding{
		k.Execute,
		k.Complete,
		k.ToggleGuide,
		k.FillGuide,
		k.PrevStep,
		k.NextChapter,
		k.ScrollUp,
		k.PrevBlock,
		k.Bottom,
		k.ToggleLogs,
		k.ToggleRaw,
		k.Quit,
	}
}

func (k keyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Execute, k.Complete, k.ScrollUp, k.PrevBlock, k.PageUp, k.Bottom},
		{k.ToggleGuide, k.FillGuide, k.PrevStep, k.NextChapter, k.ToggleLogs, k.ToggleRaw, k.Quit},
	}
}

type blockOutput struct {
	rendered string
	rawJSON  string
	isError  bool
}

type timelineBlock struct {
	id        int
	timestamp string
	kind      string // "turn", "sse", "system"
	cmdLine   string
	outputs   []blockOutput
	pending   bool
}

// --- Bubble Tea Messages ---

type serverStatusMsg struct {
	status ServerStatus
}

type sseEventMsg struct {
	actor string
	event channelsvc.SSEEvent
}

type sseStateMsg struct {
	actor  string
	active bool
	errMsg string
}

type logLineMsg struct {
	line string
}

type cmdFinishedMsg struct {
	blockID    int
	rawInput   string
	args       []string
	outputs    []blockOutput
	vars       map[string]string
	errText    string
	refreshAll bool
}

type metadataRefreshedMsg struct {
	pipelines []gate.Pipeline
	works     []WorkSummary
	hasPipes  bool
	hasWorks  bool
}

type model struct {
	cfg       Config
	ctx       context.Context
	srvMgr    *ServerManager
	sseMgr    *SSEManager
	logBuf    *LogBuffer
	completer *Completer
	guide     *guide.State
	keys      keyMap

	input       textinput.Model
	viewport    viewport.Model
	logViewport viewport.Model
	spinner     spinner.Model
	help        help.Model

	width  int
	height int

	blocks           []timelineBlock
	nextBlockID      int
	blockStartLines  []int
	realContentLines int

	history          []string
	historyIdx       int
	historyDraft     string
	busy             bool
	showGuide        bool
	showLogs         bool
	showRaw          bool
	focus            focusArea
	suggestions      SuggestionResult
	selectedIdx      int
	hintScrollOffset int
	guideCmdBoxY1    int // inclusive screen Y range of clickable guide command box
	guideCmdBoxY2    int
}

func newModel(ctx context.Context, cfg Config, srvMgr *ServerManager, sseMgr *SSEManager, logBuf *LogBuffer) model {
	ti := textinput.New()
	ti.Prompt = lipgloss.NewStyle().Foreground(render.ColorAccent).Bold(true).Render("botgate demo ❯ ")
	ti.Placeholder = "server init  |  client me --as bot  |  /help"
	ti.Focus()
	ti.CharLimit = 1024
	ti.Width = 64

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(render.ColorAccent)

	hp := help.New()
	hp.ShortSeparator = " · "

	vp := viewport.New(80, 12)
	lvp := viewport.New(80, 6)

	m := model{
		cfg:         cfg,
		ctx:         ctx,
		srvMgr:      srvMgr,
		sseMgr:      sseMgr,
		logBuf:      logBuf,
		completer:   NewCompleter(cfg.BuildRootCmd),
		guide:       guide.NewState(cfg.Course),
		keys:        defaultKeyMap(),
		input:       ti,
		viewport:    vp,
		logViewport: lvp,
		spinner:     sp,
		help:        hp,
		width:       100,
		height:      30,
		nextBlockID: 1,
		historyIdx:  -1,
		showGuide:   true,
		focus:       focusInput,
	}

	// Smart initial prefill based on whether demo workspace already exists.
	layout := demo.ResolveLayout(cfg.DefaultDir)
	if _, err := os.Stat(layout.ConfigPath); err == nil {
		m.setInputValue("server ")
		m.appendSystem("Welcome back! Workspace exists at " + layout.Dir + ". Run `server run` to start the embedded server.")
	} else {
		m.setInputValue("server ")
		m.appendSystem("Welcome to BotGate Demo TUI! No workspace found yet. Run `server init` then `server run` (or press Ctrl+F to fill the guide step). Type /help for TUI controls.")
	}
	m.refreshSuggestions()
	m.relayout()
	m.syncTimelineContent(true)
	return m
}

func (m model) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, m.spinner.Tick)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.relayout()
		m.syncTimelineContent(false)
		m.syncLogContent()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case serverStatusMsg:
		st := msg.status
		switch st.State {
		case ServerStarting:
			m.appendSystem(fmt.Sprintf("Starting embedded demo server (%s, gateway %s)...", st.ServerURL, st.GatewayURL))
		case ServerRunning:
			m.appendSystem(fmt.Sprintf("Demo server is running (%s, gateway %s). Exiting TUI stops it cleanly.", st.ServerURL, st.GatewayURL))
			cur := strings.TrimSpace(m.input.Value())
			if cur == "" || strings.HasPrefix(cur, "server") || strings.HasPrefix(cur, "demo server") {
				m.setInputValue("client ")
			}
			m.refreshSuggestions()
			cmds = append(cmds, m.refreshMetadataCmd(st.ServerURL))
		case ServerStopped:
			m.appendSystem("Embedded demo server stopped.")
			m.completer.SetPipelines(nil)
			m.completer.SetWorks(nil)
			m.refreshSuggestions()
		case ServerError:
			m.appendError("Embedded server error: " + st.Err)
		}
		m.relayout()
		return m, tea.Batch(cmds...)

	case sseEventMsg:
		rendered := render.RenderSSEEvent(msg.actor, msg.event, m.width)
		m.appendBlock(timelineBlock{
			timestamp: time.Now().Format("15:04:05"),
			kind:      "sse",
			outputs: []blockOutput{{
				rendered: rendered,
				rawJSON:  msg.event.Data,
			}},
		})
		if msg.event.Event == "work_assigned" || strings.Contains(msg.event.Data, "work_id") {
			cmds = append(cmds, m.refreshMetadataCmd(m.srvMgr.Status().ServerURL))
		}
		return m, tea.Batch(cmds...)

	case sseStateMsg:
		if msg.active {
			m.appendSystem(fmt.Sprintf("Subscribed to live inbox SSE stream for [%s].", msg.actor))
		} else if msg.errMsg != "" {
			m.appendError(fmt.Sprintf("SSE stream [%s] disconnected: %s", msg.actor, msg.errMsg))
		} else {
			m.appendSystem(fmt.Sprintf("Stopped SSE stream for [%s].", msg.actor))
		}
		return m, nil

	case logLineMsg:
		if m.showLogs {
			m.syncLogContent()
		}
		return m, nil

	case metadataRefreshedMsg:
		if msg.hasPipes {
			m.completer.SetPipelines(msg.pipelines)
		}
		if msg.hasWorks {
			m.completer.SetWorks(msg.works)
		}
		m.refreshSuggestions()
		return m, nil

	case cmdFinishedMsg:
		m.busy = false
		m.attachCommandResult(msg)
		m.guide.RecordCommand(msg.rawInput, msg.vars)
		if next := nextPrefill(msg.args, m.srvMgr.Status().State == ServerRunning, msg.errText == ""); next != "" {
			m.setInputValue(next)
		}
		m.refreshSuggestions()
		m.syncTimelineContent(true)
		m.relayout()
		if msg.refreshAll && m.srvMgr.Status().State == ServerRunning {
			cmds = append(cmds, m.refreshMetadataCmd(m.srvMgr.Status().ServerURL))
		}
		return m, tea.Batch(cmds...)

	case tea.MouseMsg:
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			if m.showGuide && m.guideCmdBoxY1 > 0 && msg.Y >= m.guideCmdBoxY1 && msg.Y <= m.guideCmdBoxY2 {
				m.fillGuideStep()
				return m, nil
			}
		}
		if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
			delta := -3
			if msg.Button == tea.MouseButtonWheelDown {
				delta = 3
			}
			if m.showLogs && msg.Y > m.height-16 {
				var cmd tea.Cmd
				m.logViewport, cmd = m.logViewport.Update(msg)
				return m, cmd
			}
			m.scrollTimelineLines(delta)
			return m, nil
		}
		return m, nil

	case tea.KeyMsg:
		// Global shortcuts intercepted before focus-specific or textinput handling.
		switch {
		case key.Matches(msg, m.keys.Quit):
			return m, tea.Quit

		// Unified Ctrl-only Guide controls.
		case key.Matches(msg, m.keys.ToggleGuide):
			m.showGuide = !m.showGuide
			m.relayout()
			m.syncTimelineContent(false)
			return m, nil

		case key.Matches(msg, m.keys.FillGuide):
			m.fillGuideStep()
			return m, nil

		case key.Matches(msg, m.keys.PrevStep):
			if m.guide.PrevStep() {
				m.showGuide = true
				m.relayout()
			}
			return m, nil

		case key.Matches(msg, m.keys.NextStep):
			if m.guide.NextStep() {
				m.showGuide = true
				m.relayout()
			}
			return m, nil

		case key.Matches(msg, m.keys.NextChapter):
			if !m.guide.NextChapter() {
				m.guide.JumpChapter(0)
			}
			m.showGuide = true
			m.relayout()
			return m, nil

		// Timeline scrolling & block top-snap navigation.
		case key.Matches(msg, m.keys.ScrollUp):
			m.scrollTimelineLines(-1)
			return m, nil

		case key.Matches(msg, m.keys.ScrollDown):
			m.scrollTimelineLines(1)
			return m, nil

		case key.Matches(msg, m.keys.PrevBlock):
			m.jumpBlock(-1)
			return m, nil

		case key.Matches(msg, m.keys.NextBlock):
			m.jumpBlock(1)
			return m, nil

		case key.Matches(msg, m.keys.PageUp):
			m.scrollTimelinePages(-1)
			return m, nil

		case key.Matches(msg, m.keys.PageDown):
			m.scrollTimelinePages(1)
			return m, nil

		case key.Matches(msg, m.keys.Bottom):
			m.scrollToRealBottom()
			return m, nil

		// Drawers & view mode.
		case key.Matches(msg, m.keys.ToggleLogs):
			m.showLogs = !m.showLogs
			m.relayout()
			m.syncLogContent()
			m.syncTimelineContent(false)
			return m, nil

		case key.Matches(msg, m.keys.ToggleRaw):
			m.showRaw = !m.showRaw
			m.syncTimelineContent(false)
			return m, nil
		}

		// Focus-specific routing: Input <-> Hints.
		if m.focus == focusHints {
			return m.handleHintsKey(msg)
		}
		return m.handleInputKey(msg)
	}

	return m, nil
}

func (m model) handleHintsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	items := m.suggestions.Items
	if len(items) == 0 {
		m.focusInputArea()
		return m, nil
	}

	switch msg.String() {
	case "esc":
		m.focusInputArea()
		return m, nil

	case "up":
		if m.selectedIdx <= 0 {
			m.focusInputArea()
			return m, nil
		}
		m.selectedIdx--
		m.ensureHintVisible()
		return m, nil

	case "down":
		if m.selectedIdx+1 < len(items) {
			m.selectedIdx++
			m.ensureHintVisible()
		}
		return m, nil

	case "enter", "tab":
		m.acceptSuggestion(items[m.selectedIdx])
		m.focusInputArea()
		return m, nil
	}

	// Any printable key or backspace smoothly returns focus to the input box.
	switch msg.Type {
	case tea.KeyRunes, tea.KeySpace, tea.KeyBackspace:
		m.focusInputArea()
		return m.handleInputKey(msg)
	}
	return m, nil
}

func (m model) handleInputKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.showLogs {
			m.showLogs = false
			m.relayout()
			m.syncTimelineContent(false)
		} else if m.historyIdx != -1 {
			m.historyIdx = -1
			m.setInputValue(m.historyDraft)
			m.refreshSuggestions()
		}
		return m, nil

	case "up":
		m.historyPrev()
		return m, nil

	case "down":
		if m.historyIdx != -1 {
			m.historyNext()
			return m, nil
		}
		if len(m.suggestions.Items) > 0 {
			m.focusHintsArea()
		}
		return m, nil

	case "tab":
		if len(m.suggestions.Items) > 0 {
			m.acceptSuggestion(m.suggestions.Items[0])
		} else {
			m.refreshSuggestions()
		}
		return m, nil

	case "enter":
		return m.handleSubmit()
	}

	prevVal := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != prevVal {
		m.selectedIdx = 0
		m.hintScrollOffset = 0
		m.refreshSuggestions()
	}
	return m, cmd
}

func (m *model) focusInputArea() {
	m.focus = focusInput
	m.input.Focus()
}

func (m *model) focusHintsArea() {
	m.focus = focusHints
	m.selectedIdx = 0
	m.hintScrollOffset = 0
	m.input.Blur()
}

func (m *model) ensureHintVisible() {
	if m.selectedIdx < m.hintScrollOffset {
		m.hintScrollOffset = m.selectedIdx
	}
	if m.selectedIdx >= m.hintScrollOffset+hintVisibleRows {
		m.hintScrollOffset = m.selectedIdx - hintVisibleRows + 1
	}
	maxOffset := max(0, len(m.suggestions.Items)-hintVisibleRows)
	if m.hintScrollOffset > maxOffset {
		m.hintScrollOffset = maxOffset
	}
	if m.hintScrollOffset < 0 {
		m.hintScrollOffset = 0
	}
}

func (m model) handleSubmit() (tea.Model, tea.Cmd) {
	raw := strings.TrimSpace(m.input.Value())
	if raw == "" {
		return m, nil
	}
	m.recordHistory(raw)
	m.focusInputArea()

	// Layer 0: `/` TUI controls.
	if strings.HasPrefix(raw, "/") {
		cmd := m.handleSlashCommand(raw)
		m.setInputValue(m.defaultPrefix())
		m.refreshSuggestions()
		m.relayout()
		m.syncTimelineContent(true)
		return m, cmd
	}

	if m.busy {
		m.appendSystem("Another command is still running — please wait a moment.")
		return m, nil
	}

	args, err := SplitArgs(raw)
	if err != nil {
		m.appendError("Parse error: " + err.Error())
		return m, nil
	}
	args = NormalizeCLIArgs(args)
	if len(args) == 0 {
		return m, nil
	}

	blockID := m.appendBlock(timelineBlock{
		timestamp: time.Now().Format("15:04:05"),
		kind:      "turn",
		cmdLine:   "botgate " + strings.Join(args, " "),
		pending:   true,
	})
	m.busy = true
	return m, m.executeCLICmd(blockID, raw, args)
}

func (m *model) handleSlashCommand(raw string) tea.Cmd {
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return nil
	}
	switch parts[0] {
	case "/quit", "/exit", "/q":
		return tea.Quit
	case "/clear":
		m.blocks = nil
		m.syncTimelineContent(true)
		return nil
	case "/raw":
		m.showRaw = !m.showRaw
		m.syncTimelineContent(false)
		if m.showRaw {
			m.appendSystem("Raw JSON view enabled.")
		} else {
			m.appendSystem("Structured card view enabled.")
		}
		return nil
	case "/logs":
		m.showLogs = !m.showLogs
		m.relayout()
		m.syncLogContent()
		return nil
	case "/guide":
		sub := "toggle"
		if len(parts) >= 2 {
			sub = parts[1]
		}
		switch sub {
		case "toggle":
			m.showGuide = !m.showGuide
		case "show", "on":
			m.showGuide = true
		case "hide", "off":
			m.showGuide = false
		case "next":
			m.showGuide = true
			if !m.guide.NextStep() {
				m.appendSystem("Already at the last guide step.")
			}
		case "prev":
			m.showGuide = true
			if !m.guide.PrevStep() {
				m.appendSystem("Already at the first guide step.")
			}
		case "fill":
			m.fillGuideStep()
		case "chapter":
			if len(parts) < 3 {
				m.appendError("Usage: /guide chapter <number>")
				return nil
			}
			var n int
			if _, err := fmt.Sscanf(parts[2], "%d", &n); err != nil || !m.guide.JumpChapter(n-1) {
				m.appendError("Invalid chapter number: " + parts[2])
				return nil
			}
			m.showGuide = true
		default:
			m.appendError("Unknown /guide subcommand: " + sub)
		}
		m.relayout()
		return nil
	case "/server":
		sub := "status"
		if len(parts) >= 2 {
			sub = parts[1]
		}
		switch sub {
		case "status":
			st := m.srvMgr.Status()
			m.appendSystem(fmt.Sprintf("Server: %s (core=%s, gateway=%s)", st.State, st.ServerURL, st.GatewayURL))
		case "stop":
			m.sseMgr.StopAll()
			m.srvMgr.Stop()
		default:
			m.appendError("Usage: /server [status|stop]")
		}
		return nil
	case "/watch":
		sub := "status"
		if len(parts) >= 2 {
			sub = parts[1]
		}
		switch sub {
		case "status":
			actors := m.sseMgr.ActiveActors()
			if len(actors) == 0 {
				m.appendSystem("No active SSE subscriptions. Try: client inbox watch --as bot")
			} else {
				m.appendSystem("Active SSE subscriptions: " + strings.Join(actors, ", "))
			}
		case "stop":
			if len(parts) >= 3 {
				if !m.sseMgr.Stop(parts[2]) {
					m.appendError("No active SSE subscription for " + parts[2])
				}
			} else {
				m.sseMgr.StopAll()
			}
		default:
			m.appendError("Usage: /watch [status|stop [actor]]")
		}
		return nil
	case "/help":
		m.appendSystem(formatTUIHelp())
		return nil
	default:
		m.appendError("Unknown TUI command: " + parts[0] + " (type /help for list)")
		return nil
	}
}

func (m *model) executeCLICmd(blockID int, rawInput string, args []string) tea.Cmd {
	ctx := m.ctx
	buildRoot := m.cfg.BuildRootCmd
	srvMgr := m.srvMgr
	sseMgr := m.sseMgr
	width := m.width

	return func() tea.Msg {
		var (
			outputs    []blockOutput
			vars       map[string]string
			refreshAll bool
			outBuf     bytes.Buffer
			errBuf     bytes.Buffer
		)

		hooks := &ExecHooks{
			OnResponse: func(meta render.ResponseMeta, resp *httpapi.Response, err error) error {
				rendered := render.RenderResponse(meta, resp, err, width)
				rawJSON := ""
				if resp != nil {
					rawJSON = resp.PrettyJSON()
				}
				outputs = append(outputs, blockOutput{
					rendered: rendered,
					rawJSON:  rawJSON,
					isError:  err != nil,
				})
				if err == nil {
					if extracted := render.ExtractDynamicVars(meta, resp); len(extracted) > 0 {
						vars = extracted
					}
					if meta.Command == "cmd" || meta.Command == "works" || meta.Command == "approve" || meta.Command == "reject" || meta.Command == "reply" || meta.Command == "event" {
						refreshAll = true
					}
				}
				return nil
			},
			OnInitSummary: func(summary demo.InitSummary) error {
				outputs = append(outputs, blockOutput{
					rendered: render.RenderInitSummary(summary, width),
				})
				return nil
			},
			OnServe: func(_ context.Context, req ServeRequest) error {
				return srvMgr.Start(ctx, req)
			},
			OnWatchInbox: func(_ context.Context, req WatchRequest) error {
				sseMgr.Start(ctx, req)
				return nil
			},
		}

		root := buildRoot(hooks)
		root.SetArgs(args)
		root.SetOut(&outBuf)
		root.SetErr(&errBuf)

		execErr := root.ExecuteContext(ctx)
		if text := strings.TrimSpace(outBuf.String()); text != "" {
			outputs = append(outputs, blockOutput{
				rendered: lipgloss.NewStyle().Foreground(render.ColorText).Render(text),
			})
		}

		errText := ""
		if execErr != nil {
			errText = execErr.Error()
			if extra := strings.TrimSpace(errBuf.String()); extra != "" && !strings.Contains(errText, extra) {
				errText += "\n" + extra
			}
		}

		return cmdFinishedMsg{
			blockID:    blockID,
			rawInput:   rawInput,
			args:       args,
			outputs:    outputs,
			vars:       vars,
			errText:    errText,
			refreshAll: refreshAll,
		}
	}
}

func (m *model) refreshMetadataCmd(serverURL string) tea.Cmd {
	ctx := m.ctx
	if serverURL == "" {
		serverURL = m.cfg.DefaultServerURL
	}
	return func() tea.Msg {
		out := metadataRefreshedMsg{}
		botClient := httpapi.New(httpapi.Config{
			BaseURL: serverURL,
			Token:   demo.DemoBotToken,
			Timeout: 2 * time.Second,
		})
		if resp, err := botClient.Query(ctx, "pipeline.list", nil); err == nil && resp != nil {
			var res gate.ExecuteResult
			if json.Unmarshal(resp.Body, &res) == nil && res.Output != nil {
				if raw, ok := res.Output["pipelines"]; ok {
					if b, err := json.Marshal(raw); err == nil {
						var pipes []gate.Pipeline
						if json.Unmarshal(b, &pipes) == nil {
							out.pipelines = pipes
							out.hasPipes = true
						}
					}
				}
			}
		}

		humanClient := httpapi.New(httpapi.Config{
			BaseURL: serverURL,
			Token:   demo.DemoHumanToken,
			Timeout: 2 * time.Second,
		})
		if resp, err := humanClient.Query(ctx, "work.list", map[string]any{"all": false}); err == nil && resp != nil {
			var res gate.ExecuteResult
			if json.Unmarshal(resp.Body, &res) == nil && res.Output != nil {
				if raw, ok := res.Output["works"]; ok {
					if b, err := json.Marshal(raw); err == nil {
						var rawWorks []struct {
							ID       string `json:"id"`
							Status   string `json:"status"`
							Assignee string `json:"assignee"`
							Prompt   string `json:"prompt"`
						}
						if json.Unmarshal(b, &rawWorks) == nil {
							for _, w := range rawWorks {
								out.works = append(out.works, WorkSummary{
									ID:       w.ID,
									Status:   w.Status,
									Assignee: w.Assignee,
									Prompt:   w.Prompt,
								})
							}
							out.hasWorks = true
						}
					}
				}
			}
		}
		return out
	}
}

func (m *model) acceptSuggestion(s Suggestion) {
	runes := []rune(m.input.Value())
	start := s.ReplaceStart
	end := s.ReplaceEnd
	if start < 0 {
		start = 0
	}
	if end > len(runes) {
		end = len(runes)
	}
	if start > end {
		start = end
	}
	insert := s.InsertText
	if s.AddSpace {
		insert += " "
	}
	next := string(runes[:start]) + insert + string(runes[end:])
	m.input.SetValue(next)
	m.input.SetCursor(start + len([]rune(insert)))
	m.selectedIdx = 0
	m.hintScrollOffset = 0
	m.refreshSuggestions()
}

func (m *model) fillGuideStep() {
	st := m.guide.CurrentStep()
	if st == nil {
		return
	}
	m.focusInputArea()
	m.setInputValue(m.guide.ResolveCommand(*st))
	m.refreshSuggestions()
	m.relayout()
}

func (m *model) setInputValue(v string) {
	m.input.SetValue(v)
	m.input.CursorEnd()
}

func (m *model) defaultPrefix() string {
	if m.srvMgr.Status().State == ServerRunning {
		return "client "
	}
	return "server "
}

func nextPrefill(args []string, serverRunning bool, succeeded bool) string {
	if len(args) >= 3 && args[0] == "demo" && args[1] == "server" && args[2] == "init" && succeeded {
		return "server run"
	}
	if len(args) >= 3 && args[0] == "demo" && args[1] == "server" && args[2] == "run" && succeeded {
		return "client "
	}
	if len(args) >= 2 && args[0] == "demo" && args[1] == "client" {
		return "client "
	}
	if serverRunning {
		return "client "
	}
	return "server "
}

func (m *model) refreshSuggestions() {
	m.suggestions = m.completer.Suggest(m.input.Value(), m.input.Position())
	if len(m.suggestions.Items) == 0 {
		m.selectedIdx = 0
		m.hintScrollOffset = 0
		if m.focus == focusHints {
			m.focusInputArea()
		}
		return
	}
	if m.selectedIdx >= len(m.suggestions.Items) {
		m.selectedIdx = len(m.suggestions.Items) - 1
	}
	m.ensureHintVisible()
}

func (m *model) recordHistory(raw string) {
	if len(m.history) == 0 || m.history[len(m.history)-1] != raw {
		m.history = append(m.history, raw)
	}
	m.historyIdx = -1
	m.historyDraft = ""
}

func (m *model) historyPrev() {
	if len(m.history) == 0 {
		return
	}
	if m.historyIdx == -1 {
		m.historyDraft = m.input.Value()
		m.historyIdx = len(m.history) - 1
	} else if m.historyIdx > 0 {
		m.historyIdx--
	}
	m.setInputValue(m.history[m.historyIdx])
	m.refreshSuggestions()
}

func (m *model) historyNext() {
	if m.historyIdx == -1 {
		return
	}
	if m.historyIdx+1 < len(m.history) {
		m.historyIdx++
		m.setInputValue(m.history[m.historyIdx])
	} else {
		m.historyIdx = -1
		m.setInputValue(m.historyDraft)
	}
	m.refreshSuggestions()
}

func (m *model) appendBlock(b timelineBlock) int {
	b.id = m.nextBlockID
	m.nextBlockID++
	m.blocks = append(m.blocks, b)
	m.syncTimelineContent(true)
	return b.id
}

func (m *model) attachCommandResult(msg cmdFinishedMsg) {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].id == msg.blockID {
			m.blocks[i].pending = false
			m.blocks[i].outputs = append(m.blocks[i].outputs, msg.outputs...)
			if msg.errText != "" && !hasErrorOutput(msg.outputs) {
				m.blocks[i].outputs = append(m.blocks[i].outputs, blockOutput{
					rendered: lipgloss.NewStyle().Foreground(render.ColorDanger).Render("✖ " + msg.errText),
					isError:  true,
				})
			}
			return
		}
	}
	// Fallback if timeline was cleared while command ran.
	if len(msg.outputs) > 0 || msg.errText != "" {
		outs := append([]blockOutput(nil), msg.outputs...)
		if msg.errText != "" && !hasErrorOutput(outs) {
			outs = append(outs, blockOutput{
				rendered: lipgloss.NewStyle().Foreground(render.ColorDanger).Render("✖ " + msg.errText),
				isError:  true,
			})
		}
		m.appendBlock(timelineBlock{
			timestamp: time.Now().Format("15:04:05"),
			kind:      "turn",
			cmdLine:   "botgate " + strings.Join(msg.args, " "),
			outputs:   outs,
		})
	}
}

func hasErrorOutput(outs []blockOutput) bool {
	for _, o := range outs {
		if o.isError {
			return true
		}
	}
	return false
}

func (m *model) appendSystem(msg string) {
	m.appendBlock(timelineBlock{
		timestamp: time.Now().Format("15:04:05"),
		kind:      "system",
		outputs: []blockOutput{{
			rendered: lipgloss.NewStyle().Foreground(render.ColorMuted).Render("ℹ " + msg),
		}},
	})
}

func (m *model) appendError(msg string) {
	m.appendBlock(timelineBlock{
		timestamp: time.Now().Format("15:04:05"),
		kind:      "system",
		outputs: []blockOutput{{
			rendered: lipgloss.NewStyle().Foreground(render.ColorDanger).Render("✖ " + msg),
			isError:  true,
		}},
	})
}

func (m *model) syncTimelineContent(scrollToBottom bool) {
	ruleWidth := max(12, m.viewport.Width-2)
	separator := "\n" + lipgloss.NewStyle().Foreground(render.ColorBorder).Render(strings.Repeat("─", ruleWidth)) + "\n"

	var (
		renderedBlocks []string
		starts         []int
		curLine        int
	)

	for i, b := range m.blocks {
		if i > 0 {
			// Separator occupies 1 blank line + 1 rule line + 1 blank line = 3 newlines between blocks.
			curLine += 3
		}
		starts = append(starts, curLine)
		text := m.renderBlock(b)
		renderedBlocks = append(renderedBlocks, text)
		curLine += strings.Count(text, "\n") + 1
	}

	m.blockStartLines = starts
	m.realContentLines = curLine

	full := strings.Join(renderedBlocks, "\n"+separator+"\n")
	// Add bottom blank padding so Shift+Left/Right can snap even the final block to the very top.
	if m.viewport.Height > 1 && len(m.blocks) > 0 {
		full += strings.Repeat("\n", m.viewport.Height-1)
	}

	prevOffset := m.viewport.YOffset
	m.viewport.SetContent(full)
	if scrollToBottom {
		m.scrollToRealBottom()
	} else {
		maxOffset := m.maxTopSnapOffset()
		if prevOffset > maxOffset {
			prevOffset = maxOffset
		}
		m.viewport.SetYOffset(max(0, prevOffset))
	}
}

func (m *model) renderBlock(b timelineBlock) string {
	switch b.kind {
	case "turn":
		badge := lipgloss.NewStyle().
			Background(render.ColorSubtle).
			Foreground(render.ColorAccent).
			Bold(true).
			Padding(0, 1).
			Render("▶ " + b.timestamp)
		cmdText := lipgloss.NewStyle().
			Foreground(render.ColorText).
			Bold(true).
			Render(b.cmdLine)
		header := badge + " " + cmdText
		if b.pending {
			header += " " + lipgloss.NewStyle().Foreground(render.ColorWarn).Italic(true).Render("running…")
		}
		if len(b.outputs) == 0 {
			return header
		}
		sections := []string{header}
		for _, out := range b.outputs {
			sections = append(sections, m.renderBlockOutput(out))
		}
		return strings.Join(sections, "\n\n")

	case "sse":
		sections := make([]string, 0, len(b.outputs))
		for _, out := range b.outputs {
			sections = append(sections, m.renderBlockOutput(out))
		}
		return strings.Join(sections, "\n\n")

	default:
		timeTag := lipgloss.NewStyle().Foreground(render.ColorMuted).Render(b.timestamp + " ")
		if len(b.outputs) == 0 {
			return timeTag
		}
		return timeTag + b.outputs[0].rendered
	}
}

func (m *model) renderBlockOutput(out blockOutput) string {
	if m.showRaw && out.rawJSON != "" {
		return lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(render.ColorBorder).
			Padding(0, 1).
			Render(lipgloss.NewStyle().Foreground(render.ColorMuted).Render("RAW JSON") + "\n" + out.rawJSON)
	}
	return out.rendered
}

func (m *model) maxRealBottomOffset() int {
	return max(0, m.realContentLines-m.viewport.Height)
}

func (m *model) maxTopSnapOffset() int {
	limit := m.maxRealBottomOffset()
	if n := len(m.blockStartLines); n > 0 && m.blockStartLines[n-1] > limit {
		limit = m.blockStartLines[n-1]
	}
	return limit
}

func (m *model) scrollToRealBottom() {
	m.viewport.SetYOffset(m.maxRealBottomOffset())
}

func (m *model) scrollTimelineLines(delta int) {
	if delta == 0 {
		return
	}
	next := m.viewport.YOffset + delta
	if next < 0 {
		next = 0
	}
	limit := m.maxTopSnapOffset()
	if next > limit {
		next = limit
	}
	m.viewport.SetYOffset(next)
}

func (m *model) scrollTimelinePages(pages int) {
	step := max(1, m.viewport.Height-1)
	m.scrollTimelineLines(pages * step)
}

func (m *model) jumpBlock(dir int) {
	if len(m.blockStartLines) == 0 {
		return
	}
	cur := m.viewport.YOffset
	if dir < 0 {
		target := 0
		for i := len(m.blockStartLines) - 1; i >= 0; i-- {
			if m.blockStartLines[i] < cur {
				target = m.blockStartLines[i]
				break
			}
		}
		m.viewport.SetYOffset(target)
		return
	}
	if dir > 0 {
		target := m.blockStartLines[len(m.blockStartLines)-1]
		for _, start := range m.blockStartLines {
			if start > cur {
				target = start
				break
			}
		}
		m.viewport.SetYOffset(target)
	}
}

func (m *model) syncLogContent() {
	lines := m.logBuf.Lines()
	if len(lines) == 0 {
		m.logViewport.SetContent(lipgloss.NewStyle().Foreground(render.ColorMuted).Render("(no server logs captured yet)"))
		return
	}
	m.logViewport.SetContent(strings.Join(lines, "\n"))
	m.logViewport.GotoBottom()
}

func formatTUIHelp() string {
	return strings.Join([]string{
		"TUI controls (use '/' prefix; omit '/' to run commands under `botgate demo`):",
		"  /guide [toggle|next|prev|fill|chapter <n>]   Manage interactive guide panel",
		"  /logs                                       Toggle background server log drawer",
		"  /raw                                        Toggle raw JSON vs structured cards",
		"  /server [status|stop]                       Inspect or stop embedded demo server",
		"  /watch [status|stop [actor]]                Inspect or stop background SSE streams",
		"  /clear                                      Clear timeline",
		"  /quit                                       Stop background services and exit",
		"Focus: default INPUT (↑/↓ history; ↓ at latest enters HINTS; ↑ at top or Esc returns).",
		"Guide (Ctrl): Ctrl+G toggle · Ctrl+F fill · Ctrl+P/N step · Ctrl+] next chapter.",
		"Timeline: Shift+↑/↓ line · Shift+←/→ jump block (top snap) · PgUp/PgDn page · Ctrl+B bottom.",
	}, "\n")
}
