package channelbinding

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

// Message aliases the standalone channel service Message model.
type Message = channelsvc.Message

// SSEHub aliases the standalone channel service SSEHub.
type SSEHub = channelsvc.SSEHub

// Binding is a thin BotGate plugin adapter wrapping pkg/services/channel.
// It always persists messages locally in SQLite (DBPath) so messages are never lost,
// and optionally forwards live SSE push notifications to an external Channel Endpoint.
type Binding struct {
	svc    *channelsvc.Service
	client *channelsvc.Client
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds configuration for the Channel/Inbox plugin.
// DBPath is always used for local message persistence; Endpoint is an optional
// external Channel HTTP base URL (e.g. http://127.0.0.1:8081/channel) for best-effort
// real-time SSE push notifications.
type Config struct {
	DBPath   string `koanf:"db_path" json:"db_path" yaml:"db_path"`
	Endpoint string `koanf:"endpoint" json:"endpoint" yaml:"endpoint"`
}

// DefaultConfig returns the default Channel plugin configuration.
func DefaultConfig() Config {
	return Config{
		DBPath: "./data/inbox.db",
	}
}

// Validate checks Channel plugin configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}

// New creates a Channel Binding storing messages in dbPath (e.g. ./data/inbox.db).
func New(dbPath string) *Binding {
	return NewWithConfig(Config{DBPath: dbPath})
}

// NewWithConfig creates a Channel Binding from Config.
func NewWithConfig(cfg Config) *Binding {
	if strings.TrimSpace(cfg.DBPath) == "" {
		cfg.DBPath = "./data/inbox.db"
	}
	b := &Binding{
		svc: channelsvc.New(cfg.DBPath),
	}
	if ep := strings.TrimSpace(cfg.Endpoint); ep != "" {
		b.client = channelsvc.NewClient(ep, nil)
	}
	return b
}

func (b *Binding) Name() string { return "channel" }

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.svc.Open(); err != nil {
		return err
	}
	r.AddBackground("channel-db-lifecycle", func(ctx context.Context, _ plugin.Host) error {
		<-ctx.Done()
		_ = b.svc.Close()
		return nil
	})

	r.RegisterStep(&channelSendExec{svc: b.svc, client: b.client})
	r.RegisterStep(&inboxListExec{svc: b.svc})
	return nil
}

type channelSendExec struct {
	svc    *channelsvc.Service
	client *channelsvc.Client
}

func (e *channelSendExec) Type() string { return "channel.send" }

func (e *channelSendExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: false, Modes: plugin.StepBoth}
}

func (e *channelSendExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	to, _ := step.Config["to"].(string)
	if to == "" {
		return nil, fmt.Errorf("channel.send requires 'to' agent id")
	}
	kind, _ := step.Config["kind"].(string)
	if kind == "" {
		kind = "message"
	}

	var payloadMap map[string]any
	switch v := step.Config["payload"].(type) {
	case map[string]any:
		payloadMap = v
	case nil:
		payloadMap = map[string]any{}
	default:
		payloadMap = map[string]any{"message": fmt.Sprint(v)}
	}
	if state.Run != nil {
		if _, ok := payloadMap["run_id"]; !ok {
			payloadMap["run_id"] = state.Run.ID
		}
		if _, ok := payloadMap["pipeline"]; !ok {
			payloadMap["pipeline"] = state.Run.PipelineName
		}
	}

	// 1. Always persist locally first so messages are never lost.
	msg, err := e.svc.Send(ctx, to, kind, payloadMap)
	if err != nil {
		return nil, err
	}

	// 2. Best-effort push to external SSE/notification endpoint if configured.
	if e.client != nil {
		if err := e.client.Notify(ctx, msg); err != nil {
			log.Printf("[channel.notify -> %s] best-effort push failed (message persisted locally): %v", to, err)
		}
	}

	return map[string]any{
		"message_id": msg.ID,
		"to":         msg.TargetID,
		"kind":       msg.Kind,
	}, nil
}

type inboxListExec struct {
	svc *channelsvc.Service
}

func (e *inboxListExec) Type() string { return "inbox.list" }

func (e *inboxListExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: true, Modes: plugin.StepBoth}
}

func (e *inboxListExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	targetID, _ := step.Config["target_id"].(string)
	if targetID == "" {
		targetID, _ = state.Inputs["target_id"].(string)
	}
	if targetID == "" && state.Vars != nil {
		if id, err := state.Vars.Get(ctx, "runner", "actor_id"); err == nil && id != "" {
			targetID = id
		}
	}
	if targetID == "" {
		return nil, gate.ErrUnauthorized
	}

	afterID, _ := step.Config["after"].(string)
	if afterID == "" {
		afterID, _ = state.Inputs["after"].(string)
	}
	limit := 50
	limitVal := step.Config["limit"]
	if limitVal == nil {
		limitVal = state.Inputs["limit"]
	}
	switch lv := limitVal.(type) {
	case int:
		if lv > 0 {
			limit = lv
		}
	case int64:
		if lv > 0 {
			limit = int(lv)
		}
	case float64:
		if lv > 0 {
			limit = int(lv)
		}
	}

	msgs, err := e.svc.List(ctx, targetID, afterID, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": msgs}, nil
}
