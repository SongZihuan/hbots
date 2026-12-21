package notifybinding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
	notifysvc "github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

// Binding wraps pkg/services/notify for push, callback verify, and inbox pull.
type Binding struct {
	cfg    Config
	secret string
	svc    *notifysvc.Service
	inbox  *channelsvc.Service
	mu     sync.Mutex
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds Notify plugin settings. Keep signing_secret empty in git.
type Config struct {
	DBPath           string        `koanf:"db_path" json:"db_path" yaml:"db_path"`
	WebhookURL       string        `koanf:"webhook_url" json:"webhook_url" yaml:"webhook_url"`
	Adapter          string        `koanf:"adapter" json:"adapter" yaml:"adapter"`
	ActionURL        string        `koanf:"action_url" json:"action_url" yaml:"action_url"`
	SigningSecret    string        `koanf:"signing_secret" json:"signing_secret" yaml:"signing_secret"`
	SigningSecretEnv string        `koanf:"signing_secret_env" json:"signing_secret_env" yaml:"signing_secret_env"`
	Timeout          time.Duration `koanf:"timeout" json:"timeout" yaml:"timeout"`
	MaxAttempts      int           `koanf:"max_attempts" json:"max_attempts" yaml:"max_attempts"`
}

func DefaultConfig() Config {
	return Config{DBPath: "./data/notify.db", Adapter: notifysvc.AdapterWebhook, SigningSecretEnv: "NOTIFY_SIGNING_SECRET", Timeout: 10 * time.Second, MaxAttempts: 3}
}

func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.Timeout < 0 || c.MaxAttempts < 0 {
		return fmt.Errorf("timeout and max_attempts must be >= 0")
	}
	_, err := notifysvc.LookupAdapter(c.Adapter)
	return err
}

func firstNonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
}

func NewWithConfig(cfg Config) *Binding {
	def := DefaultConfig()
	cfg.DBPath = firstNonEmpty(cfg.DBPath, def.DBPath)
	cfg.Adapter = firstNonEmpty(cfg.Adapter, def.Adapter)
	if cfg.Timeout <= 0 {
		cfg.Timeout = def.Timeout
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = def.MaxAttempts
	}
	secret := strings.TrimSpace(cfg.SigningSecret)
	if secret == "" {
		secret = os.Getenv(firstNonEmpty(cfg.SigningSecretEnv, def.SigningSecretEnv))
	}
	return &Binding{cfg: cfg, secret: secret, svc: notifysvc.New(notifysvc.Config{SigningSecret: secret, Timeout: cfg.Timeout, MaxAttempts: cfg.MaxAttempts}), inbox: channelsvc.New(cfg.DBPath)}
}

func (b *Binding) Name() string              { return "notify" }
func (b *Binding) Close() error              { return b.inbox.Close() }
func (b *Binding) Notifier() plugin.Notifier { return b }
func (b *Binding) Notify(ctx context.Context, to, kind string, payload map[string]any) error {
	_, err := (&stepExec{b: b, stepType: "notify.send"}).send(ctx, gate.StepSpec{Config: map[string]any{"to": to, "kind": kind, "payload": payload}}, nil)
	return err
}

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.inbox.Open(); err != nil {
		return err
	}
	r.RegisterStep(&stepExec{b: b, stepType: "notify.send"})
	r.RegisterStep(&stepExec{b: b, stepType: "notify.verify"})
	r.RegisterStep(&stepExec{b: b, stepType: "notify.pull"})
	r.AddBackground("notify-db-lifecycle", func(ctx context.Context, _ plugin.Host) error {
		<-ctx.Done()
		_ = b.inbox.Close()
		return nil
	})
	return nil
}

type stepExec struct {
	b        *Binding
	stepType string
}

func (e *stepExec) Type() string { return e.stepType }
func (e *stepExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: e.stepType != "notify.send", Modes: plugin.StepBoth}
}

func (e *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	switch e.stepType {
	case "notify.send":
		return e.send(ctx, step, state)
	case "notify.verify":
		return e.verify(step, state)
	default:
		return e.pull(ctx, step, state)
	}
}

func (e *stepExec) send(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	to := cfgString(step, state, "to")
	rawURL := strings.TrimSpace(e.b.cfg.WebhookURL)
	adapter := firstNonEmpty(cfgString(step, state, "adapter"), e.b.cfg.Adapter)
	localOnly := strings.EqualFold(strings.TrimSpace(adapter), notifysvc.AdapterLocal)
	if to == "" || (!localOnly && rawURL == "") {
		return nil, fmt.Errorf("notify.send requires 'to' and plugin webhook_url")
	}
	kind := firstNonEmpty(cfgString(step, state, "kind"), "approval")
	payload := maps.Clone(cfgMap(step, state, "payload"))
	if action := strings.TrimSpace(e.b.cfg.ActionURL); action != "" {
		if _, ok := payload["action_url"]; !ok {
			payload["action_url"] = action
		}
	}
	if state != nil && state.Run != nil {
		if _, ok := payload["run_id"]; !ok {
			payload["run_id"] = state.Run.ID
		}
	}
	payload = notifysvc.RedactMap(payload)
	key := cfgString(step, state, "idempotency_key")
	if key == "" {
		key = defaultKey(to, kind, adapter, payload)
	}
	res := notifysvc.DeliveryResult{Adapter: adapter, Delivered: true}
	if !localOnly {
		var err error
		res, err = e.b.svc.Deliver(ctx, notifysvc.DeliveryRequest{URL: rawURL, Adapter: adapter, IdempotencyKey: key, Message: notifysvc.Message{To: to, Kind: kind, Payload: payload}})
		if err != nil {
			return nil, err
		}
	}
	msgID, err := e.persistInbox(ctx, to, kind, key, payload)
	if err != nil {
		return nil, err
	}
	return map[string]any{"delivered": res.Delivered, "status_code": res.StatusCode, "attempts": res.Attempts, "signed": res.Signed, "adapter": res.Adapter, "message_id": msgID, "to": to, "kind": kind}, nil
}

func (e *stepExec) persistInbox(ctx context.Context, to, kind, key string, payload map[string]any) (string, error) {
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	if id, err := e.findInbox(ctx, to, key); err != nil {
		return "", err
	} else if id != "" {
		return id, nil
	}
	stored := maps.Clone(payload)
	stored["idempotency_key"] = key
	msg, err := e.b.inbox.Send(ctx, to, kind, stored)
	if err != nil {
		return "", err
	}
	return msg.ID, nil
}

func (e *stepExec) findInbox(ctx context.Context, to, key string) (string, error) {
	after := ""
	for {
		msgs, err := e.b.inbox.List(ctx, to, after, 200)
		if err != nil {
			return "", err
		}
		for _, msg := range msgs {
			if msg != nil && msg.Payload["idempotency_key"] == key {
				return msg.ID, nil
			}
		}
		if len(msgs) < 200 {
			return "", nil
		}
		after = msgs[len(msgs)-1].ID
	}
}

func defaultKey(to, kind, adapter string, payload map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"to": to, "kind": kind, "adapter": adapter, "payload": payload})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (e *stepExec) verify(step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	body, err := callbackBody(first(step, state, "body"))
	if err != nil {
		return nil, err
	}
	msg, err := notifysvc.ParseCallback(e.b.secret, body, cfgString(step, state, "timestamp"), cfgString(step, state, "signature"), time.Now(), notifysvc.DefaultMaxSkew)
	if err != nil {
		return nil, err
	}
	return map[string]any{"to": msg.To, "kind": msg.Kind, "payload": msg.Payload}, nil
}

func (e *stepExec) pull(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	actor := ""
	if state != nil && state.Vars != nil {
		actor, _ = state.Vars.Get(ctx, "runner", "actor_id")
	}
	if actor == "" {
		return nil, gate.ErrUnauthorized
	}
	if want := cfgString(step, state, "target_id"); want != "" && want != actor {
		return nil, gate.ErrUnauthorized
	}
	msgs, err := e.b.inbox.List(ctx, actor, cfgString(step, state, "after"), cfgLimit(step, state))
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": msgs}, nil
}

func first(step gate.StepSpec, state *plugin.StepState, key string) any {
	if v, ok := step.Config[key]; ok && v != nil {
		return v
	}
	if state != nil {
		return state.Inputs[key]
	}
	return nil
}

func cfgString(step gate.StepSpec, state *plugin.StepState, key string) string {
	if v, _ := first(step, state, key).(string); strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return ""
}

func cfgMap(step gate.StepSpec, state *plugin.StepState, key string) map[string]any {
	if m, ok := first(step, state, key).(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func cfgLimit(step gate.StepSpec, state *plugin.StepState) int {
	switch lv := first(step, state, "limit").(type) {
	case int:
		if lv > 0 {
			return lv
		}
	case int64:
		if lv > 0 {
			return int(lv)
		}
	case float64:
		if lv > 0 {
			return int(lv)
		}
	}
	return 50
}

func callbackBody(v any) ([]byte, error) {
	switch body := v.(type) {
	case string:
		if strings.TrimSpace(body) != "" {
			return []byte(body), nil
		}
	case []byte:
		if len(body) > 0 {
			return body, nil
		}
	}
	return nil, fmt.Errorf("notify.verify requires raw 'body'")
}
