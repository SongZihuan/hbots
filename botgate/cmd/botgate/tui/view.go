package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
)

func (m *model) relayout() {
	if m.width < 48 {
		m.width = 48
	}
	if m.height < 18 {
		m.height = 18
	}

	m.input.Width = max(16, m.width-22)
	m.viewport.Width = max(20, m.width-2)
	m.logViewport.Width = max(20, m.width-4)
	m.help.Width = max(20, m.width-2)

	headerH := lipgloss.Height(m.renderHeader())
	guideH := 0
	m.guideCmdBoxY1 = 0
	m.guideCmdBoxY2 = 0
	if m.showGuide {
		gView, relY1, relY2 := m.renderGuidePanel()
		guideH = lipgloss.Height(gView)
		if relY1 >= 0 {
			m.guideCmdBoxY1 = headerH + relY1
			m.guideCmdBoxY2 = headerH + relY2
		}
	}

	logsH := 0
	if m.showLogs {
		logsH = 7
		m.logViewport.Height = max(3, logsH-2)
	}

	inputH := lipgloss.Height(m.renderInputBox())
	hintsH := lipgloss.Height(m.renderHintsPanel())
	helpH := lipgloss.Height(m.renderFooter())

	vpHeight := m.height - headerH - guideH - logsH - inputH - hintsH - helpH
	if vpHeight < 3 {
		vpHeight = 3
	}
	m.viewport.Height = vpHeight
}

// View renders the fixed 6-layer layout:
//  1. Header status bar (display-only)
//  2. Guide panel (collapsible)
//  3. Timeline viewport (+ optional server logs drawer)
//  4. Input bar (border highlights when focused)
//  5. Fixed-height Hints bar (always below input; border highlights when focused)
//  6. Footer shortcut bar (display-only)
func (m model) View() string {
	var sections []string
	sections = append(sections, m.renderHeader())

	if m.showGuide {
		gView, _, _ := m.renderGuidePanel()
		sections = append(sections, gView)
	}

	sections = append(sections, m.viewport.View())

	if m.showLogs {
		sections = append(sections, m.renderLogsDrawer())
	}

	sections = append(sections, m.renderInputBox())
	sections = append(sections, m.renderHintsPanel())
	sections = append(sections, m.renderFooter())
	return strings.Join(sections, "\n")
}

func (m model) renderHeader() string {
	st := m.srvMgr.Status()
	srvLabel := render.StatusBadge(string(st.State))
	if st.State == ServerStarting {
		srvLabel = m.spinner.View() + " " + srvLabel
	}

	sseActors := m.sseMgr.ActiveActors()
	sseText := lipgloss.NewStyle().Foreground(render.ColorMuted).Render("SSE: off")
	if len(sseActors) > 0 {
		sseText = lipgloss.NewStyle().Foreground(render.ColorSuccess).Render("SSE: " + strings.Join(sseActors, ", "))
	}

	viewMode := "Cards"
	if m.showRaw {
		viewMode = "Raw JSON"
	}

	focusLabel := "INPUT"
	if m.focus == focusHints {
		focusLabel = "HINTS"
	}
	focusPill := lipgloss.NewStyle().
		Background(render.ColorSubtle).
		Foreground(render.ColorAccent).
		Bold(true).
		Padding(0, 1).
		Render(focusLabel)

	brand := lipgloss.NewStyle().Bold(true).Foreground(render.ColorAccent).Render("BotGate Demo")
	meta := fmt.Sprintf("  %s  |  %s  |  View: %s  |  Focus: %s", srvLabel, sseText, viewMode, focusPill)
	if m.busy {
		meta += "  |  " + m.spinner.View() + " running"
	}

	return lipgloss.NewStyle().
		Width(m.width).
		Border(lipgloss.NormalBorder(), false, false, true, false).
		BorderForeground(render.ColorBorder).
		Padding(0, 1).
		Render(brand + meta)
}

func (m model) renderGuidePanel() (rendered string, cmdRelY1, cmdRelY2 int) {
	ch := m.guide.CurrentChapter()
	st := m.guide.CurrentStep()
	if ch == nil || st == nil {
		return "", -1, -1
	}

	check := "○"
	if m.guide.IsStepCompleted(st.ID) {
		check = lipgloss.NewStyle().Foreground(render.ColorSuccess).Render("✓")
	}

	header := fmt.Sprintf("%s  Chapter %d/%d: %s  %s",
		lipgloss.NewStyle().Bold(true).Foreground(render.ColorAccent).Render("GUIDE"),
		m.guide.ChapterIdx+1,
		len(m.guide.Course.Chapters),
		ch.Title,
		lipgloss.NewStyle().Foreground(render.ColorMuted).Render(fmt.Sprintf("· Step %d/%d  (Ctrl+P/N step · Ctrl+] ch · Ctrl+F fill · Ctrl+G hide)", m.guide.StepIdx+1, len(ch.Steps))),
	)

	stepTitle := fmt.Sprintf("%s %s", check, lipgloss.NewStyle().Bold(true).Foreground(render.ColorText).Render(st.Title))
	desc := lipgloss.NewStyle().Foreground(render.ColorMuted).Width(max(20, m.width-6)).Render(st.Description)

	resolved := m.guide.ResolveCommand(*st)
	cmdBox := lipgloss.NewStyle().
		Background(render.ColorSubtle).
		Foreground(render.ColorAccent).
		Bold(true).
		Padding(0, 1).
		Render("▶ " + resolved + lipgloss.NewStyle().Foreground(render.ColorMuted).Bold(false).Render("   (click or Ctrl+F to fill)"))

	inner := strings.Join([]string{header, stepTitle, desc, cmdBox}, "\n")
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(render.ColorBorder).
		Width(max(24, m.width-2)).
		Padding(0, 1).
		Render(inner)

	prefixLines := lipgloss.Height(strings.Join([]string{header, stepTitle, desc}, "\n"))
	cmdRelY1 = 1 + prefixLines
	cmdRelY2 = cmdRelY1 + lipgloss.Height(cmdBox) - 1
	return box, cmdRelY1, cmdRelY2
}

func (m model) renderLogsDrawer() string {
	title := lipgloss.NewStyle().Bold(true).Foreground(render.ColorInfo).Render("SERVER LOGS") +
		lipgloss.NewStyle().Foreground(render.ColorMuted).Render(fmt.Sprintf("  (%d lines · Ctrl+L to hide)", len(m.logBuf.Lines())))
	body := title + "\n" + m.logViewport.View()
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(render.ColorInfo).
		Width(max(24, m.width-2)).
		Padding(0, 1).
		Render(body)
}

func (m model) renderInputBox() string {
	borderColor := render.ColorBorder
	if m.focus == focusInput {
		borderColor = render.ColorAccent
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Width(max(24, m.width-2)).
		Padding(0, 1).
		Render(m.input.View())
}

// renderHintsPanel ALWAYS renders the exact same height (1 context line + hintVisibleRows rows + borders)
// so the input box above never jumps while typing.
func (m model) renderHintsPanel() string {
	borderColor := render.ColorBorder
	if m.focus == focusHints {
		borderColor = render.ColorAccent
	}

	items := m.suggestions.Items
	innerW := max(20, m.width-4)

	hintText := m.suggestions.ContextHint
	if hintText == "" {
		if len(items) > 0 {
			hintText = "Suggestions ready"
		} else {
			hintText = "Type a command under `botgate demo` or '/' for TUI controls"
		}
	}

	var cue string
	switch {
	case m.focus == focusHints && len(items) > 0:
		cue = fmt.Sprintf("[%d/%d · ↑/↓ move · Enter/Tab pick · Esc back]", m.selectedIdx+1, len(items))
	case len(items) > 0:
		cue = fmt.Sprintf("[%d · ↓ browse · Tab fill]", len(items))
	default:
		cue = "[0]"
	}

	cueW := lipgloss.Width(cue)
	leftMax := max(8, innerW-cueW-2)
	leftLine := lipgloss.NewStyle().Foreground(render.ColorInfo).Italic(true).Render(truncateLine(hintText, leftMax))
	gap := max(1, innerW-lipgloss.Width(leftLine)-cueW)
	contextLine := leftLine + strings.Repeat(" ", gap) + lipgloss.NewStyle().Foreground(render.ColorMuted).Render(cue)

	rows := make([]string, 0, 1+hintVisibleRows)
	rows = append(rows, contextLine)

	start := m.hintScrollOffset
	if start < 0 {
		start = 0
	}
	for i := 0; i < hintVisibleRows; i++ {
		idx := start + i
		if idx >= len(items) {
			if len(items) == 0 && i == 0 {
				rows = append(rows, lipgloss.NewStyle().Foreground(render.ColorMuted).Render("  (no matching suggestions)"))
			} else {
				rows = append(rows, "")
			}
			continue
		}
		item := items[idx]
		prefix := "  "
		labelStyle := lipgloss.NewStyle().Foreground(render.ColorText)
		tagStyle := lipgloss.NewStyle().Foreground(render.ColorAccent)
		descStyle := lipgloss.NewStyle().Foreground(render.ColorMuted)
		if m.focus == focusHints && idx == m.selectedIdx {
			prefix = lipgloss.NewStyle().Foreground(render.ColorAccent).Bold(true).Render("▸ ")
			labelStyle = labelStyle.Bold(true).Foreground(render.ColorAccent)
		} else if m.focus == focusInput && idx == 0 {
			prefix = lipgloss.NewStyle().Foreground(render.ColorMuted).Render("· ")
		}

		label := truncateLine(item.Label, 24)
		line := fmt.Sprintf("%s%-24s %s %s",
			prefix,
			labelStyle.Render(label),
			tagStyle.Render(item.Tag),
			descStyle.Render(truncateLine(item.Description, max(10, innerW-36))),
		)
		rows = append(rows, line)
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Width(max(24, m.width-2)).
		Padding(0, 1).
		Render(strings.Join(rows, "\n"))
}

func (m model) renderFooter() string {
	return lipgloss.NewStyle().
		Padding(0, 1).
		Render(m.help.View(m.keys))
}

func truncateLine(s string, maxLen int) string {
	if maxLen <= 3 {
		return ""
	}
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= maxLen {
		return string(r)
	}
	return string(r[:maxLen-1]) + "…"
}
