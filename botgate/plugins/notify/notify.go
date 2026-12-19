package notifybinding

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
	notifysvc "github.com/SongZihuan/hbots/botgate/pkg/services/notify"
)

// Binding is a thin BotGate plugin adapter wrapping pkg/services/notify.
// It exposes notify.send / notify.approval for outbound push and notify.inbox
// for identity-scoped pull. Recipient webhook URLs are read from auth ChannelConfig.
type Binding struct {
	cfg    Config
	svc    *notifysvc.Service
	auth   *authsvc.Service
	client *channelsvc.Client
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds configuration for the Notify plugin.
type Config struct {
	InboxDBPath     string `koanf:"inbox_db_path" json:"inbox_db_path" yaml:"inbox_db_path"`
	AuthDBPath      string `koanf:"auth_db_path" json:"auth_db_path" yaml:"auth_db_path"`
	HumanWebhookURL string `koanf:"human_webhook_url" json:"human_webhook_url" yaml:"human_webhook_url"`
	SigningSecret   string `koanf:"signing_secret" json:"signing_secret" yaml:"signing_secret"`
	ActionBaseURL   string `koanf:"action_base_url" json:"action_base_url" yaml:"action_base_url"`
	Endpoint        string `koanf:"endpoint" json:"endpoint" yaml:"endpoint"`
	MaxAttempts     int    `koanf:"max_attempts" json:"max_attempts" yaml:"max_attempts"`
}

// DefaultConfig returns the default Notify plugin configuration.
func DefaultConfig() Config {
	return Config{
		InboxDBPath: "./data/inbox.db",
		AuthDBPath:  "./data/auth.db",
		MaxAttempts: 3,
	}
}

// Validate checks Notify plugin configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.InboxDBPath) == "" {
		return fmt.Errorf("inbox_db_path is required")
	}
	if c.MaxAttempts < 0 {
		return fmt.Errorf("max_attempts must be >= 0")
	}
	return nil
}

// NewWithConfig creates a Notify Binding from Config.
func NewWithConfig(cfg Config) *Binding {
	def := DefaultConfig()
	if strings.TrimSpace(cfg.InboxDBPath) == "" {
		cfg.InboxDBPath = def.InboxDBPath
	}
	if strings.TrimSpace(cfg.AuthDBPath) == "" {
		cfg.AuthDBPath = def.AuthDBPath
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = def.MaxAttempts
	}
	b := &Binding{
		cfg: cfg,
		svc: notifysvc.New(notifysvc.Config{
			InboxDBPath:     cfg.InboxDBPath,
			HumanWebhookURL: cfg.HumanWebhookURL,
			SigningSecret:   cfg.SigningSecret,
			ActionBaseURL:   cfg.ActionBaseURL,
			MaxAttempts:     cfg.MaxAttempts,
		}),
		auth: authsvc.New(cfg.AuthDBPath),
	}
	if ep := strings.TrimSpace(cfg.Endpoint); ep != "" {
		b.client = channelsvc.NewClient(ep, nil)
	}
	return b
}

func (b *Binding) Name() string { return "notify" }

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.svc.Open(); err != nil {
		return err
	}
	if b.auth != nil {
		if err := b.auth.Open(); err != nil {
			_ = b.svc.Close()
			return err
		}
	}

	r.RegisterStep(&stepExec{binding: b, stepType: "notify.send"})
	r.RegisterStep(&stepExec{binding: b, stepType: "notify.approval"})
	r.RegisterStep(&stepExec{binding: b, stepType: "notify.inbox"})

	r.AddBackground("notify-db-lifecycle", func(ctx context.Context, _ plugin.Host) error {
		<-ctx.Done()
		_ = b.Close()
		return nil
	})
	return nil
}

// Close closes notify inbox and auth lookup handles.
func (b *Binding) Close() error {
	var first error
	if b.svc != nil {
		if err := b.svc.Close(); err != nil && first == nil {
			first = err
		}
	}
	if b.auth != nil {
		if err := b.auth.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Service returns the underlying standalone notify service.
func (b *Binding) Service() *notifysvc.Service { return b.svc }

type stepExec struct {
	binding  *Binding
	stepType string
}

func (e *stepExec) Type() string { return e.stepType }

func (e *stepExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{
		ReadOnly: e.stepType == "notify.inbox",
		Modes:    plugin.StepBoth,
	}
}

func (e *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	switch e.stepType {
	case "notify.send":
		return e.execSend(ctx, step, state)
	case "notify.approval":
		return e.execApproval(ctx, step, state)
	case "notify.inbox":
		return e.execInbox(ctx, step, state)
	default:
		return nil, fmt.Errorf("unknown notify step %q", e.stepType)
	}
}

func (e *stepExec) execSend(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	to := stringStep(step, "to")
	if to == "" {
		return nil, fmt.Errorf("notify.send requires 'to' target id")
	}
	kind := stringStep(step, "kind")
	if kind == "" {
		kind = "message"
	}
	payload := mapConfig(step.Config["payload"])
	if state != nil && state.Run != nil {
		payload["run_id"] = state.Run.ID
		payload["pipeline"] = state.Run.PipelineName
	}
	recipient, err := e.binding.resolveRecipient(ctx, to, stringStep(step, "webhook_url"))
	if err != nil {
		return nil, err
	}
	res, err := e.binding.svc.Send(ctx, notifysvc.Notice{
		To:        to,
		Kind:      kind,
		Payload:   payload,
		Recipient: recipient,
	})
	if err != nil && (res == nil || res.MessageID == "") {
		return nil, err
	}
	e.binding.forwardLive(ctx, res, to)
	return deliveryOutputAfterPush(res, err), nil
}

func (e *stepExec) execApproval(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	to := stringStep(step, "to")
	workID := stringStep(step, "work_id")
	if to == "" || workID == "" {
		return nil, fmt.Errorf("notify.approval requires 'to' and 'work_id'")
	}
	recipient, err := e.binding.resolveRecipient(ctx, to, stringStep(step, "webhook_url"))
	if err != nil {
		return nil, err
	}
	fields := map[string]string{}
	if raw, ok := step.Config["fields"].(map[string]any); ok {
		for k, v := range raw {
			fields[k] = fmt.Sprint(v)
		}
	}
	res, err := e.binding.svc.NotifyApproval(ctx, notifysvc.ApprovalNotice{
		To:        to,
		WorkID:    workID,
		RunID:     runID(state),
		Pipeline:  pipelineName(state),
		Assignee:  to,
		Prompt:    stringStep(step, "prompt"),
		Params:    mapConfig(step.Config["params"]),
		Fields:    fields,
		ActionURL: e.binding.cfg.ActionBaseURL,
		Recipient: recipient,
	})
	if err != nil && (res == nil || res.MessageID == "") {
		return nil, err
	}
	e.binding.forwardLive(ctx, res, to)
	return deliveryOutputAfterPush(res, err), nil
}

func (e *stepExec) execInbox(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	actorID := ""
	if state != nil && state.Vars != nil {
		if id, err := state.Vars.Get(ctx, "runner", "actor_id"); err == nil {
			actorID = id
		}
	}
	if actorID == "" {
		return nil, gate.ErrUnauthorized
	}
	if targetID := firstNonEmpty(stringStep(step, "target_id"), stringInput(state, "target_id")); targetID != "" && targetID != actorID {
		return nil, fmt.Errorf("%w: inbox query is limited to the authenticated identity", gate.ErrForbidden)
	}

	afterID := firstNonEmpty(stringStep(step, "after"), stringInput(state, "after"))
	limit := 50
	if n := intConfig(step, state, "limit"); n > 0 {
		limit = n
	}
	msgs, err := e.binding.svc.QueryInbox(ctx, actorID, afterID, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": msgs}, nil
}

func (b *Binding) resolveRecipient(ctx context.Context, id, webhookOverride string) (notifysvc.Recipient, error) {
	recipient := notifysvc.Recipient{ID: id, WebhookURL: strings.TrimSpace(webhookOverride)}
	if b.auth == nil {
		return recipient, nil
	}
	ident, err := b.auth.GetByID(ctx, id)
	if err != nil {
		if err == gate.ErrNotFound {
			return recipient, nil
		}
		return recipient, err
	}
	recipient.ChannelType = ident.ChannelType
	if recipient.WebhookURL == "" && ident.ChannelConfig != nil {
		recipient.WebhookURL = strings.TrimSpace(ident.ChannelConfig["webhook_url"])
	}
	return recipient, nil
}

func (b *Binding) forwardLive(ctx context.Context, res *notifysvc.DeliveryResult, to string) {
	if b.client == nil || res == nil || res.MessageID == "" {
		return
	}
	kind := res.Kind
	if kind == "" {
		kind = "message"
	}
	msg := &channelsvc.Message{
		ID:       res.MessageID,
		TargetID: to,
		Kind:     kind,
		Payload:  res.Payload,
	}
	if err := b.client.Notify(ctx, msg); err != nil {
		log.Printf("[notify.live -> %s] best-effort SSE forward failed (message persisted locally)", to)
	}
}

func deliveryOutputAfterPush(res *notifysvc.DeliveryResult, pushErr error) map[string]any {
	out := deliveryOutput(res)
	if pushErr != nil {
		log.Printf("[notify] outbound push failed after inbox persist")
		out["delivered"] = false
		out["error"] = "outbound push failed"
	}
	return out
}

func deliveryOutput(res *notifysvc.DeliveryResult) map[string]any {
	if res == nil {
		return map[string]any{}
	}
	return map[string]any{
		"message_id": res.MessageID,
		"delivered":  res.Delivered,
		"inbox_only": res.InboxOnly,
		"attempts":   res.Attempts,
	}
}

func stringStep(step gate.StepSpec, key string) string {
	if v, ok := step.Config[key].(string); ok && v != "" {
		return v
	}
	return ""
}

func stringInput(state *plugin.StepState, key string) string {
	if state == nil {
		return ""
	}
	if v, ok := state.Inputs[key].(string); ok && v != "" {
		return v
	}
	return ""
}

func intConfig(step gate.StepSpec, state *plugin.StepState, key string) int {
	if n := asInt(step.Config[key]); n > 0 {
		return n
	}
	if state != nil {
		return asInt(state.Inputs[key])
	}
	return 0
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func mapConfig(v any) map[string]any {
	sanitized := sanitizeValue(v)
	if m, ok := sanitized.(map[string]any); ok && m != nil {
		return m
	}
	if sanitized == nil {
		return map[string]any{}
	}
	return map[string]any{"value": sanitized}
}

func sanitizeValue(v any) any {
	switch val := v.(type) {
	case plugin.SecretRef:
		return val.Redacted()
	case plugin.SecretTemplate:
		return val.Redacted()
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = sanitizeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeValue(item)
		}
		return out
	default:
		return v
	}
}

func runID(state *plugin.StepState) string {
	if state != nil && state.Run != nil {
		return state.Run.ID
	}
	return ""
}

func pipelineName(state *plugin.StepState) string {
	if state != nil && state.Run != nil {
		return state.Run.PipelineName
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
