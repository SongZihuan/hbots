package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

func newTestModel() model {
	srv := NewServerManager("http://127.0.0.1:8080", "http://127.0.0.1:8081")
	sse := NewSSEManager()
	lb := NewLogBuffer(100)
	return newModel(context.Background(), Config{
		BuildRootCmd:      testBuildRoot,
		DefaultDir:        "/tmp/botgate-tui-test-nonexistent",
		DefaultServerURL:  "http://127.0.0.1:8080",
		DefaultGatewayURL: "http://127.0.0.1:8081",
	}, srv, sse, lb)
}

func TestPromptPrefixAndFixedHintsHeight(t *testing.T) {
	m := newTestModel()
	m.width = 100
	m.height = 32
	m.relayout()

	if !strings.Contains(m.input.Prompt, "botgate demo") {
		t.Fatalf("expected 'botgate demo' prompt, got %q", m.input.Prompt)
	}
	if m.input.Value() != "server " {
		t.Fatalf("expected initial value 'server ', got %q", m.input.Value())
	}

	// Height of hints panel must stay identical for 0, 2, and 12 suggestions.
	m.completer.SetPipelines(nil)
	m.setInputValue("zzzzzz")
	m.refreshSuggestions()
	h0 := lipgloss.Height(m.renderHintsPanel())

	m.setInputValue("server ")
	m.refreshSuggestions()
	h2 := lipgloss.Height(m.renderHintsPanel())

	var many []gate.Pipeline
	for i := 0; i < 12; i++ {
		many = append(many, gate.Pipeline{
			Name:        fmt.Sprintf("pipe-%02d", i),
			Kind:        gate.KindCommand,
			Mode:        gate.ModeSync,
			Description: "test pipeline",
		})
	}
	m.completer.SetPipelines(many)
	m.setInputValue("client cmd ")
	m.refreshSuggestions()
	h12 := lipgloss.Height(m.renderHintsPanel())

	if h0 != h2 || h2 != h12 {
		t.Fatalf("hints panel height jumped: h0=%d h2=%d h12=%d", h0, h2, h12)
	}

	// Layout order: input bar must appear above hints panel.
	view := m.View()
	idxInput := strings.Index(view, "botgate demo")
	idxHints := strings.Index(view, "pipe-00")
	if idxInput < 0 || idxHints < 0 || idxInput > idxHints {
		t.Fatalf("expected input box above hints panel (idxInput=%d, idxHints=%d)", idxInput, idxHints)
	}
}

func TestFocusStateMachineAndHistory(t *testing.T) {
	m := newTestModel()
	m.setInputValue("ser")
	m.refreshSuggestions()
	m.recordHistory("server init")

	// Default focus is input.
	if m.focus != focusInput {
		t.Fatalf("expected default focusInput")
	}

	// Up browses history; Down walks back to draft before entering hints.
	nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if nm.(model).input.Value() != "server init" {
		t.Fatalf("expected history 'server init', got %q", nm.(model).input.Value())
	}
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyDown})
	if nm.(model).focus != focusInput || nm.(model).input.Value() != "ser" {
		t.Fatalf("expected Down from history to restore draft in focusInput, got focus=%d val=%q", nm.(model).focus, nm.(model).input.Value())
	}

	// Down at latest layer enters focusHints.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyDown})
	if nm.(model).focus != focusHints {
		t.Fatalf("expected Down at latest layer to enter focusHints")
	}

	// Up at top returns to focusInput.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyUp})
	if nm.(model).focus != focusInput {
		t.Fatalf("expected Up at top of hints to return to focusInput")
	}

	// Re-enter hints, verify Esc returns to focusInput.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyDown})
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if nm.(model).focus != focusInput {
		t.Fatalf("expected Esc in hints to return to focusInput")
	}

	// Re-enter hints, verify typing a rune returns to focusInput and appends char.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyDown})
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	if nm.(model).focus != focusInput || nm.(model).input.Value() != "serv" {
		t.Fatalf("expected typing in hints to return to input and type 'v', got focus=%d val=%q", nm.(model).focus, nm.(model).input.Value())
	}

	// Tab/Enter in hints inserts suggestion and returns to focusInput.
	m2 := nm.(model)
	m2.setInputValue("ser")
	m2.refreshSuggestions()
	nm2, _ := m2.Update(tea.KeyMsg{Type: tea.KeyDown})
	nm2, _ = nm2.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if nm2.(model).focus != focusInput || nm2.(model).input.Value() != "server " {
		t.Fatalf("expected Enter in hints to insert 'server ' and return to input, got focus=%d val=%q", nm2.(model).focus, nm2.(model).input.Value())
	}
}

func TestCtrlGuideAndSlashToggles(t *testing.T) {
	m := newTestModel()
	var nm tea.Model = m

	nm, _ = nm.Update(tea.WindowSizeMsg{Width: 90, Height: 28})
	if out := nm.(model).View(); !strings.Contains(out, "BotGate Demo") {
		t.Fatalf("expected header in view, got:\n%s", out)
	}

	// Ctrl+F fills short demo command.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlF})
	if got := nm.(model).input.Value(); got != "server init" {
		t.Fatalf("expected Ctrl+F to fill 'server init', got %q", got)
	}

	// Ctrl+N / Ctrl+P step forward/back.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	if nm.(model).guide.StepIdx != 1 {
		t.Fatalf("expected Ctrl+N to move to step 1, got %d", nm.(model).guide.StepIdx)
	}
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	if nm.(model).guide.StepIdx != 0 {
		t.Fatalf("expected Ctrl+P to move back to step 0, got %d", nm.(model).guide.StepIdx)
	}

	// Ctrl+] jumps to next chapter.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlCloseBracket})
	if nm.(model).guide.ChapterIdx != 1 {
		t.Fatalf("expected Ctrl+] to move to chapter 1, got %d", nm.(model).guide.ChapterIdx)
	}

	// Ctrl+G toggles guide drawer.
	before := nm.(model).showGuide
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlG})
	if nm.(model).showGuide == before {
		t.Fatalf("expected Ctrl+G to toggle showGuide")
	}

	// Slash toggles.
	updated := nm.(model)
	updated.handleSlashCommand("/logs")
	if !updated.showLogs {
		t.Fatalf("expected /logs to enable showLogs")
	}
	updated.handleSlashCommand("/raw")
	if !updated.showRaw {
		t.Fatalf("expected /raw to enable showRaw")
	}

	// /quit triggers tea.Quit.
	updated.setInputValue("/quit")
	_, qCmd := updated.handleSubmit()
	if qCmd == nil {
		t.Fatalf("expected /quit to return a quit command")
	}
}

func TestTurnBlocksTopSnapAndScrolling(t *testing.T) {
	m := newTestModel()
	m.width = 90
	m.height = 24
	m.showGuide = false
	m.relayout()

	for i := 0; i < 6; i++ {
		id := m.appendBlock(timelineBlock{
			timestamp: fmt.Sprintf("12:00:%02d", i),
			kind:      "turn",
			cmdLine:   fmt.Sprintf("botgate demo client cmd p-%d", i),
			outputs: []blockOutput{{
				rendered: "line 1\nline 2\nline 3",
			}},
		})
		if id <= 0 {
			t.Fatalf("expected positive block id")
		}
	}

	// After appending, viewport should be at real bottom.
	if m.viewport.YOffset != m.maxRealBottomOffset() {
		t.Fatalf("expected YOffset=%d at real bottom, got %d", m.maxRealBottomOffset(), m.viewport.YOffset)
	}

	// Shift+Left snaps previous block to top.
	nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftLeft})
	cur := nm.(model).viewport.YOffset
	found := false
	for _, s := range nm.(model).blockStartLines {
		if s == cur {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected Shift+Left to snap to a block start line, got YOffset=%d starts=%v", cur, nm.(model).blockStartLines)
	}

	// Shift+Right moves forward to next block (can snap even final block to top with bottom padding).
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyShiftRight})
	mAfter := nm.(model)
	if mAfter.viewport.YOffset <= cur {
		t.Fatalf("expected Shift+Right to advance past %d, got %d", cur, mAfter.viewport.YOffset)
	}

	// Shift+Up / Shift+Down scroll 1 line.
	beforeLine := mAfter.viewport.YOffset
	nm, _ = mAfter.Update(tea.KeyMsg{Type: tea.KeyShiftUp})
	if nm.(model).viewport.YOffset != beforeLine-1 {
		t.Fatalf("expected Shift+Up to scroll -1 line from %d, got %d", beforeLine, nm.(model).viewport.YOffset)
	}
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyShiftDown})
	if nm.(model).viewport.YOffset != beforeLine {
		t.Fatalf("expected Shift+Down to scroll +1 line back to %d, got %d", beforeLine, nm.(model).viewport.YOffset)
	}

	// Ctrl+B jumps straight to real bottom.
	nm, _ = nm.Update(tea.KeyMsg{Type: tea.KeyCtrlB})
	mBottom := nm.(model)
	if mBottom.viewport.YOffset != mBottom.maxRealBottomOffset() {
		t.Fatalf("expected Ctrl+B to jump to real bottom %d, got %d", mBottom.maxRealBottomOffset(), mBottom.viewport.YOffset)
	}
}

func TestNextPrefillAndAsyncMessages(t *testing.T) {
	if got := nextPrefill([]string{"demo", "server", "init"}, false, true); got != "server run" {
		t.Fatalf("after init got %q", got)
	}
	if got := nextPrefill([]string{"demo", "server", "run"}, true, true); got != "client " {
		t.Fatalf("after run got %q", got)
	}
	if got := nextPrefill([]string{"demo", "client", "me"}, true, true); got != "client " {
		t.Fatalf("after client me got %q", got)
	}

	m := newTestModel()
	nm, _ := m.Update(serverStatusMsg{status: ServerStatus{State: ServerRunning, ServerURL: "http://127.0.0.1:8080", GatewayURL: "http://127.0.0.1:8081"}})
	if got := nm.(model).input.Value(); got != "client " {
		t.Fatalf("expected input prefilled to 'client ' when server starts, got %q", got)
	}

	nm2, _ := nm.Update(sseEventMsg{actor: "sales-bot", event: channelsvc.SSEEvent{Event: "run_completed", Data: `{"reason":"notice_delivered"}`}})
	if !strings.Contains(nm2.(model).viewport.View(), "notice_delivered") {
		t.Fatalf("expected SSE event rendered in timeline viewport")
	}
}
