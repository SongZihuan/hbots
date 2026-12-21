package tui

import (
	"context"
	"log"
	"log/slog"

	tea "github.com/charmbracelet/bubbletea"

	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

// Run launches the interactive BotGate Demo TUI inside the alternate screen buffer,
// redirects global Go/slog loggers into the in-memory log drawer, and ensures all
// embedded server & SSE background tasks are shut down cleanly on exit.
func Run(ctx context.Context, cfg Config) error {
	logBuf := NewLogBuffer(500)
	prevLogOut := log.Writer()
	prevSlog := slog.Default()
	log.SetOutput(logBuf)
	slog.SetDefault(slog.New(slog.NewTextHandler(logBuf, nil)))
	defer func() {
		log.SetOutput(prevLogOut)
		slog.SetDefault(prevSlog)
	}()

	srvMgr := NewServerManager(cfg.DefaultServerURL, cfg.DefaultGatewayURL)
	sseMgr := NewSSEManager()

	m := newModel(ctx, cfg, srvMgr, sseMgr, logBuf)
	prog := tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
		tea.WithContext(ctx),
	)

	srvMgr.SetOnStatus(func(st ServerStatus) {
		prog.Send(serverStatusMsg{status: st})
	})
	sseMgr.SetCallbacks(
		func(actor string, ev channelsvc.SSEEvent) {
			prog.Send(sseEventMsg{actor: actor, event: ev})
		},
		func(actor string, active bool, errMsg string) {
			prog.Send(sseStateMsg{actor: actor, active: active, errMsg: errMsg})
		},
	)
	logBuf.SetOnLine(func(line string) {
		prog.Send(logLineMsg{line: line})
	})

	defer func() {
		// Stop callbacks before shutdown so nothing sends to a finished program.
		logBuf.SetOnLine(nil)
		srvMgr.SetOnStatus(nil)
		sseMgr.SetCallbacks(nil, nil)
		sseMgr.StopAll()
		srvMgr.Stop()
	}()

	_, err := prog.Run()
	return err
}
