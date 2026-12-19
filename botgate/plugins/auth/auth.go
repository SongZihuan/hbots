package authbinding

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

// Identity aliases the standalone auth service Identity model.
type Identity = authsvc.Identity

// IdentitySource aliases the standalone auth service external IdentitySource interface.
type IdentitySource = authsvc.IdentitySource

// Binding is a thin BotGate plugin adapter wrapping pkg/services/auth.Service.
// It exposes `auth.verify`, `auth.me`, and `auth.update` steps to Starlark pipelines.
type Binding struct {
	svc *authsvc.Service
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds configuration for the Auth plugin.
type Config struct {
	DBPath string `koanf:"db_path" json:"db_path" yaml:"db_path"`
}

// DefaultConfig returns the default Auth plugin configuration.
func DefaultConfig() Config {
	return Config{
		DBPath: "./data/auth.db",
	}
}

// Validate checks Auth plugin configuration invariants.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}

// New creates an Auth Binding backed by dbPath (default ./data/auth.db) with
// optional external IdentitySources evaluated before local tokens.
func New(dbPath string, sources ...IdentitySource) *Binding {
	return NewWithConfig(Config{DBPath: dbPath}, sources...)
}

// NewWithConfig creates an Auth Binding from Config with optional external IdentitySources.
func NewWithConfig(cfg Config, sources ...IdentitySource) *Binding {
	if cfg.DBPath == "" {
		cfg.DBPath = "./data/auth.db"
	}
	return &Binding{
		svc: authsvc.New(cfg.DBPath, sources...),
	}
}

// Service returns the underlying standalone auth service.
func (b *Binding) Service() *authsvc.Service { return b.svc }

func (b *Binding) Name() string { return "auth" }

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.svc.Open(); err != nil {
		return err
	}

	r.RegisterStep(&stepExec{svc: b.svc, stepType: "auth.verify"})
	r.RegisterStep(&stepExec{svc: b.svc, stepType: "auth.me"})
	r.RegisterStep(&stepExec{svc: b.svc, stepType: "auth.update"})

	r.AddBackground("auth-db-lifecycle", func(ctx context.Context, _ plugin.Host) error {
		<-ctx.Done()
		_ = b.svc.Close()
		return nil
	})
	return nil
}

// Open opens and migrates auth.db if not already open.
func (b *Binding) Open() error { return b.svc.Open() }

// Close closes auth.db.
func (b *Binding) Close() error { return b.svc.Close() }

// SeedIdentities inserts the provided identities if their IDs are not yet present in auth.db.
func (b *Binding) SeedIdentities(ctx context.Context, identities []*Identity) error {
	return b.svc.SeedIdentities(ctx, identities)
}

// SeedDefaults inserts demo Bot (sales-bot) and Human (ops-lead) identities if absent.
func (b *Binding) SeedDefaults(ctx context.Context) error {
	return b.svc.SeedDefaults(ctx)
}

// ResolveToken resolves a credential against external IdentitySources and local auth.db.
func (b *Binding) ResolveToken(ctx context.Context, token string) (*Identity, error) {
	return b.svc.ResolveToken(ctx, token)
}

// --- StepExecutor: auth.verify / auth.me / auth.update ---

type stepExec struct {
	svc      *authsvc.Service
	stepType string
}

func (e *stepExec) Type() string { return e.stepType }

func (e *stepExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{
		ReadOnly: e.stepType != "auth.update",
		Modes:    plugin.StepBoth,
	}
}

func (e *stepExec) resolveFromState(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (*Identity, error) {
	var token string
	if rawTok, ok := step.Config["token"]; ok && rawTok != nil {
		resolved, err := plugin.ResolveSecrets(ctx, rawTok, state.Secrets)
		if err != nil {
			return nil, err
		}
		token, _ = resolved.(string)
	}
	if token == "" && state.Secrets != nil {
		if t, err := state.Secrets.Get(ctx, "runner", "token"); err == nil {
			token = t
		}
	}
	return e.svc.ResolveToken(ctx, token)
}

func (e *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	switch e.stepType {
	case "auth.verify":
		id, err := e.resolveFromState(ctx, step, state)
		if err != nil {
			return nil, err
		}
		if reqRole, ok := step.Config["role"].(string); ok && reqRole != "" && !id.HasRole(reqRole) {
			return nil, fmt.Errorf("%w: identity %q lacks role %q", gate.ErrForbidden, id.ID, reqRole)
		}
		if rawAllowed, ok := step.Config["allowed"].([]any); ok && len(rawAllowed) > 0 {
			matched := false
			for _, item := range rawAllowed {
				s, _ := item.(string)
				if s == "*" || s == id.ID {
					matched = true
					break
				}
				if role, ok := strings.CutPrefix(s, "role:"); ok && id.HasRole(role) {
					matched = true
					break
				}
			}
			if !matched {
				return nil, fmt.Errorf("%w: identity %q is not in allowed list", gate.ErrForbidden, id.ID)
			}
		}
		if state.SetRunVar != nil {
			state.SetRunVar("actor_id", id.ID)
			state.SetRunVar("actor_name", id.Name)
		}
		return map[string]any{
			"ok":     true,
			"id":     id.ID,
			"source": id.Source,
			"name":   id.Name,
			"roles":  id.Roles,
		}, nil

	case "auth.me":
		id, err := e.resolveFromState(ctx, step, state)
		if err != nil {
			return nil, err
		}
		return map[string]any{"identity": id}, nil

	case "auth.update":
		id, err := e.resolveFromState(ctx, step, state)
		if err != nil {
			return nil, err
		}
		if name, ok := step.Config["name"].(string); ok && name != "" {
			id.Name = name
		} else if name, ok := state.Inputs["name"].(string); ok && name != "" {
			id.Name = name
		}
		if chType, ok := step.Config["channel_type"].(string); ok && chType != "" {
			id.ChannelType = chType
		} else if chType, ok := state.Inputs["channel_type"].(string); ok && chType != "" {
			id.ChannelType = chType
		}
		if webhookURL, ok := step.Config["webhook_url"].(string); ok {
			if id.ChannelConfig == nil {
				id.ChannelConfig = map[string]string{}
			}
			id.ChannelConfig["webhook_url"] = webhookURL
		} else if webhookURL, ok := state.Inputs["webhook_url"].(string); ok {
			if id.ChannelConfig == nil {
				id.ChannelConfig = map[string]string{}
			}
			id.ChannelConfig["webhook_url"] = webhookURL
		}
		id.UpdatedAt = time.Now().UTC()
		if err := e.svc.Upsert(ctx, id); err != nil {
			return nil, err
		}
		return map[string]any{
			"id":             id.ID,
			"name":           id.Name,
			"channel_type":   id.ChannelType,
			"channel_config": id.ChannelConfig,
		}, nil

	default:
		return nil, fmt.Errorf("unknown auth step %q", e.stepType)
	}
}
