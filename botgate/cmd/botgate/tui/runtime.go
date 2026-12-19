package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/SongZihuan/hbots/botgate/internal/demo"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

// ServerState represents the lifecycle state of the embedded demo server.
type ServerState string

const (
	ServerStopped  ServerState = "stopped"
	ServerStarting ServerState = "starting"
	ServerRunning  ServerState = "running"
	ServerError    ServerState = "error"
)

// LogBuffer is a thread-safe ring buffer capturing log lines for the TUI /logs drawer.
type LogBuffer struct {
	mu      sync.Mutex
	lines   []string
	max     int
	partial string
	onLine  func(string)
}

// NewLogBuffer creates a LogBuffer storing up to maxLines lines.
func NewLogBuffer(maxLines int) *LogBuffer {
	if maxLines <= 0 {
		maxLines = 500
	}
	return &LogBuffer{
		max:   maxLines,
		lines: make([]string, 0, min(maxLines, 64)),
	}
}

// SetOnLine registers an optional callback invoked for each completed log line.
func (b *LogBuffer) SetOnLine(fn func(string)) {
	b.mu.Lock()
	b.onLine = fn
	b.mu.Unlock()
}

// Write implements io.Writer.
func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	combined := b.partial + string(p)
	parts := strings.Split(combined, "\n")
	b.partial = parts[len(parts)-1]
	completed := parts[:len(parts)-1]
	var added []string
	for _, line := range completed {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if len(b.lines) >= b.max {
			copy(b.lines, b.lines[1:])
			b.lines[len(b.lines)-1] = line
		} else {
			b.lines = append(b.lines, line)
		}
		added = append(added, line)
	}
	cb := b.onLine
	b.mu.Unlock()

	if cb != nil {
		for _, line := range added {
			cb(line)
		}
	}
	return len(p), nil
}

// Lines returns a snapshot copy of captured log lines.
func (b *LogBuffer) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.lines))
	copy(out, b.lines)
	return out
}

// ServerStatus describes a state transition in ServerManager.
type ServerStatus struct {
	State      ServerState
	ServerURL  string
	GatewayURL string
	Err        string
}

// ServerManager supervises an in-process demo.Serve instance inside the TUI.
type ServerManager struct {
	mu         sync.Mutex
	state      ServerState
	serverURL  string
	gatewayURL string
	lastErr    string
	cancel     context.CancelFunc
	done       chan struct{}
	onStatus   func(ServerStatus)
}

// NewServerManager creates a ServerManager initially in ServerStopped state.
func NewServerManager(defaultServerURL, defaultGatewayURL string) *ServerManager {
	if defaultServerURL == "" {
		defaultServerURL = demo.DefaultServerURL
	}
	if defaultGatewayURL == "" {
		defaultGatewayURL = demo.DefaultGatewayURL
	}
	return &ServerManager{
		state:      ServerStopped,
		serverURL:  defaultServerURL,
		gatewayURL: defaultGatewayURL,
	}
}

// SetOnStatus configures the callback invoked whenever server state changes.
func (m *ServerManager) SetOnStatus(fn func(ServerStatus)) {
	m.mu.Lock()
	m.onStatus = fn
	m.mu.Unlock()
}

// Status returns the current server snapshot.
func (m *ServerManager) Status() ServerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ServerStatus{
		State:      m.state,
		ServerURL:  m.serverURL,
		GatewayURL: m.gatewayURL,
		Err:        m.lastErr,
	}
}

func (m *ServerManager) emit(state ServerState, serverURL, gatewayURL, errMsg string) {
	m.mu.Lock()
	m.state = state
	if serverURL != "" {
		m.serverURL = serverURL
	}
	if gatewayURL != "" {
		m.gatewayURL = gatewayURL
	}
	m.lastErr = errMsg
	st := ServerStatus{
		State:      m.state,
		ServerURL:  m.serverURL,
		GatewayURL: m.gatewayURL,
		Err:        m.lastErr,
	}
	cb := m.onStatus
	m.mu.Unlock()

	if cb != nil {
		cb(st)
	}
}

// Start launches demo.Serve in a background goroutine if not already running.
func (m *ServerManager) Start(parentCtx context.Context, req ServeRequest) error {
	m.mu.Lock()
	if m.state == ServerStarting || m.state == ServerRunning {
		st := m.state
		m.mu.Unlock()
		return fmt.Errorf("demo server is already %s (%s)", st, m.serverURL)
	}
	srvURL, gwURL := resolveEffectiveURLs(req)
	runCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done
	m.state = ServerStarting
	m.serverURL = srvURL
	m.gatewayURL = gwURL
	m.lastErr = ""
	cb := m.onStatus
	m.mu.Unlock()

	if cb != nil {
		cb(ServerStatus{State: ServerStarting, ServerURL: srvURL, GatewayURL: gwURL})
	}

	go func() {
		defer close(done)
		err := demo.Serve(runCtx, req.Dir, req.ConfigFile, req.GatewayAddr, req.SetList)
		m.mu.Lock()
		// Ignore stale goroutine callbacks if a newer start replaced us.
		if m.done != done {
			m.mu.Unlock()
			return
		}
		wasCancelled := runCtx.Err() != nil
		m.cancel = nil
		m.mu.Unlock()

		if err != nil && !wasCancelled {
			m.emit(ServerError, srvURL, gwURL, err.Error())
		} else {
			m.emit(ServerStopped, srvURL, gwURL, "")
		}
	}()

	// Poll /healthz to transition Starting -> Running once the listener is up.
	go func() {
		hc := httpapi.New(httpapi.Config{BaseURL: srvURL, Timeout: 500 * time.Millisecond})
		deadline := time.Now().Add(10 * time.Second)
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-runCtx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				if _, err := hc.Healthz(runCtx); err == nil {
					m.mu.Lock()
					active := m.done == done && m.state == ServerStarting
					m.mu.Unlock()
					if active {
						m.emit(ServerRunning, srvURL, gwURL, "")
					}
					return
				}
				if time.Now().After(deadline) {
					return
				}
			}
		}
	}()

	return nil
}

// Stop cancels the embedded server and waits briefly for graceful shutdown.
func (m *ServerManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.mu.Unlock()

	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

func resolveEffectiveURLs(req ServeRequest) (serverURL, gatewayURL string) {
	serverURL = demo.DefaultServerURL
	gatewayURL = demo.DefaultGatewayURL

	layout := demo.ResolveLayout(req.Dir)
	cfgPath := strings.TrimSpace(req.ConfigFile)
	if cfgPath == "" {
		cfgPath = layout.ConfigPath
	}
	if data, err := os.ReadFile(cfgPath); err == nil {
		var raw struct {
			Server struct {
				HTTP struct {
					Addr string `yaml:"addr"`
				} `yaml:"http"`
			} `yaml:"server"`
		}
		if yaml.Unmarshal(data, &raw) == nil && strings.TrimSpace(raw.Server.HTTP.Addr) != "" {
			serverURL = addrToURL(raw.Server.HTTP.Addr)
		}
	}
	for _, ov := range req.SetList {
		k, v, ok := strings.Cut(ov, "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) == "server.http.addr" && strings.TrimSpace(v) != "" {
			serverURL = addrToURL(v)
		}
	}
	if strings.TrimSpace(req.GatewayAddr) != "" {
		gatewayURL = addrToURL(req.GatewayAddr)
	}
	return serverURL, gatewayURL
}

func addrToURL(addr string) string {
	a := strings.TrimSpace(addr)
	if strings.HasPrefix(a, "http://") || strings.HasPrefix(a, "https://") {
		return strings.TrimRight(a, "/")
	}
	if strings.HasPrefix(a, ":") {
		return "http://127.0.0.1" + a
	}
	return "http://" + a
}

// SSEManager manages background inbox SSE subscriptions without blocking TUI input.
type SSEManager struct {
	mu      sync.Mutex
	subs    map[string]context.CancelFunc
	onEvent func(actor string, ev channelsvc.SSEEvent)
	onState func(actor string, active bool, errMsg string)
}

// NewSSEManager creates an empty SSEManager.
func NewSSEManager() *SSEManager {
	return &SSEManager{subs: map[string]context.CancelFunc{}}
}

// SetCallbacks wires event and lifecycle callbacks into Bubble Tea.
func (s *SSEManager) SetCallbacks(onEvent func(string, channelsvc.SSEEvent), onState func(string, bool, string)) {
	s.mu.Lock()
	s.onEvent = onEvent
	s.onState = onState
	s.mu.Unlock()
}

// ActiveActors returns sorted actor labels currently subscribed to SSE.
func (s *SSEManager) ActiveActors() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.subs))
	for k := range s.subs {
		out = append(out, k)
	}
	// Deterministic small-slice insertion sort.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

// Start begins watching inbox SSE for req (replacing any existing stream for the same actor label).
func (s *SSEManager) Start(parentCtx context.Context, req WatchRequest) {
	actor := strings.TrimSpace(req.ActorLabel)
	if actor == "" {
		actor = "agent"
	}
	watchCtx, cancel := context.WithCancel(parentCtx)

	s.mu.Lock()
	if prev, ok := s.subs[actor]; ok {
		prev()
	}
	s.subs[actor] = cancel
	onEvent := s.onEvent
	onState := s.onState
	s.mu.Unlock()

	if onState != nil {
		onState(actor, true, "")
	}

	go func() {
		c := demo.NewClient(httpapi.Config{
			BaseURL: req.ServerURL,
			Token:   req.Token,
			Timeout: req.Timeout,
		}, req.GatewayURL)

		err := c.WatchInbox(watchCtx, func(ev channelsvc.SSEEvent) error {
			if onEvent != nil {
				onEvent(actor, ev)
			}
			return nil
		})

		s.mu.Lock()
		delete(s.subs, actor)
		s.mu.Unlock()

		errMsg := ""
		if err != nil && watchCtx.Err() == nil {
			errMsg = err.Error()
		}
		if onState != nil {
			onState(actor, false, errMsg)
		}
	}()
}

// Stop cancels the SSE subscription for actor.
func (s *SSEManager) Stop(actor string) bool {
	s.mu.Lock()
	cancel, ok := s.subs[actor]
	if ok {
		delete(s.subs, actor)
	}
	s.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// StopAll cancels all active SSE subscriptions.
func (s *SSEManager) StopAll() {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.subs))
	for k, c := range s.subs {
		cancels = append(cancels, c)
		delete(s.subs, k)
	}
	s.mu.Unlock()
	for _, c := range cancels {
		c()
	}
}
