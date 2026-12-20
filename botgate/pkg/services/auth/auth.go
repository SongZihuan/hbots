package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Identity represents a Bot or Human actor managed by the auth service.
// (Source, ExternalID) deduplicates federated users across renames while ID
// remains the immutable internal audit key.
type Identity struct {
	ID            string            `json:"id"`
	Source        string            `json:"source"`
	ExternalID    string            `json:"external_id"`
	Name          string            `json:"name"`
	Token         string            `json:"-"`
	Roles         []string          `json:"roles"`
	ChannelType   string            `json:"channel_type"`
	ChannelConfig map[string]string `json:"channel_config"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	keepAuth      bool
}

// HasRole reports whether the identity carries role.
func (id *Identity) HasRole(role string) bool {
	return slices.Contains(id.Roles, role)
}

// IdentitySource validates an external credential (e.g. enterprise OIDC/SSO JWT)
// and returns an Identity whose (Source, ExternalID) will be JIT-provisioned
// into auth.db for immutable audit traceability.
type IdentitySource interface {
	Name() string
	Verify(ctx context.Context, token string) (*Identity, error)
}

// Service is a standalone identity & authentication service backed by SQLite (auth.db).
type Service struct {
	dbPath  string
	db      *sql.DB
	sources []IdentitySource
	tokens  *TokenStore
}

// New creates a standalone Auth Service backed by dbPath (default ./data/auth.db)
// with optional external IdentitySources evaluated before local tokens.
func New(dbPath string, sources ...IdentitySource) *Service {
	if dbPath == "" {
		dbPath = "./data/auth.db"
	}
	return &Service{
		dbPath:  dbPath,
		sources: sources,
	}
}

// Open opens and migrates auth.db if not already open.
func (s *Service) Open() error {
	if s.db != nil {
		return nil
	}
	if s.dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(s.dbPath), 0o755); err != nil {
			return fmt.Errorf("create auth db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		return fmt.Errorf("open auth sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return err
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS identities (
	id             TEXT PRIMARY KEY,
	source         TEXT NOT NULL DEFAULT 'local',
	external_id    TEXT NOT NULL DEFAULT '',
	name           TEXT NOT NULL,
	token          TEXT UNIQUE,
	roles          TEXT NOT NULL DEFAULT '[]',
	channel_type   TEXT NOT NULL DEFAULT 'sse',
	channel_config TEXT NOT NULL DEFAULT '{}',
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_identities_source_external ON identities(source, external_id);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return err
	}
	s.db = db
	if s.dbPath != ":memory:" {
		store, err := OpenTokenStore(filepath.Join(filepath.Dir(s.dbPath), "tokens.json"))
		if err != nil {
			_ = db.Close()
			s.db = nil
			return err
		}
		s.tokens = store
	}
	return nil
}

// Close closes auth.db.
func (s *Service) Close() error {
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// SeedIdentities inserts the provided identities if their IDs are not yet present in auth.db.
func (s *Service) SeedIdentities(ctx context.Context, identities []*Identity) error {
	if err := s.Open(); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, src := range identities {
		if src == nil || src.ID == "" {
			continue
		}
		if _, err := s.GetByID(ctx, src.ID); err == nil {
			continue
		}
		cp := *src
		if cp.Source == "" {
			cp.Source = "local"
		}
		if cp.ExternalID == "" {
			cp.ExternalID = cp.ID
		}
		if cp.ChannelConfig == nil {
			cp.ChannelConfig = map[string]string{}
		}
		if cp.CreatedAt.IsZero() {
			cp.CreatedAt = now
		}
		if cp.UpdatedAt.IsZero() {
			cp.UpdatedAt = now
		}
		if err := s.Upsert(ctx, &cp); err != nil {
			return err
		}
	}
	return nil
}

// SeedDefaults inserts demo Bot (sales-bot) and Human (ops-lead) identities if absent.
func (s *Service) SeedDefaults(ctx context.Context) error {
	return s.SeedIdentities(ctx, []*Identity{
		{
			ID:            "sales-bot",
			Source:        "local",
			ExternalID:    "sales-bot",
			Name:          "Sales Bot",
			Token:         "bg_bot_7f3a9c",
			Roles:         []string{"bot", "sales"},
			ChannelType:   "sse",
			ChannelConfig: map[string]string{},
		},
		{
			ID:            "ops-lead",
			Source:        "local",
			ExternalID:    "ops-lead",
			Name:          "Ops Lead (Human)",
			Token:         "bg_human_4e8d2b",
			Roles:         []string{"human", "ops-approver"},
			ChannelType:   "cli",
			ChannelConfig: map[string]string{},
		},
	})
}

// ResolveToken resolves a credential against external IdentitySources (with JIT
// deduplicated provisioning) and then falls back to local tokens in auth.db.
func (s *Service) ResolveToken(ctx context.Context, token string) (*Identity, error) {
	if token == "" {
		return nil, gate.ErrUnauthorized
	}
	for _, src := range s.sources {
		if src == nil {
			continue
		}
		id, err := src.Verify(ctx, token)
		if err != nil {
			if errors.Is(err, gate.ErrUnauthorized) {
				continue
			}
			return nil, err
		}
		if id != nil {
			if id.Source == "" {
				id.Source = src.Name()
			}
			if id.ExternalID == "" {
				id.ExternalID = id.ID
			}
			return s.Ensure(ctx, id)
		}
	}
	if s.tokens != nil {
		id, err := s.tokens.Verify(ctx, token)
		if err == nil {
			return s.bindFileToken(ctx, id)
		}
		if !errors.Is(err, gate.ErrUnauthorized) {
			return nil, err
		}
	}
	id, err := s.GetByToken(ctx, token)
	if errors.Is(err, gate.ErrNotFound) {
		return nil, gate.ErrUnauthorized
	}
	return id, err
}

// ResolveTargetID maps an inbound token to an identity's immutable internal ID.
func (s *Service) ResolveTargetID(ctx context.Context, token string) (string, error) {
	id, err := s.ResolveToken(ctx, token)
	if err != nil {
		return "", err
	}
	return id.ID, nil
}

// Ensure deduplicates an external identity by (Source, ExternalID), preserving its
// immutable internal ID while refreshing Name and Roles.
func (s *Service) Ensure(ctx context.Context, in *Identity) (*Identity, error) {
	src := in.Source
	if src == "" {
		src = "local"
	}
	extID := in.ExternalID
	if extID == "" {
		extID = in.ID
	}
	if extID == "" {
		return nil, fmt.Errorf("identity external_id or id is required")
	}
	existing, err := s.GetBySourceExternal(ctx, src, extID)
	if err == nil {
		if in.Name != "" {
			existing.Name = in.Name
		}
		if in.Roles != nil {
			existing.Roles = in.Roles
		}
		if in.ChannelType != "" {
			existing.ChannelType = in.ChannelType
		}
		for k, v := range in.ChannelConfig {
			existing.ChannelConfig[k] = v
		}
		existing.UpdatedAt = time.Now().UTC()
		if err := s.Upsert(ctx, existing); err != nil {
			return nil, err
		}
		return existing, nil
	}
	if !errors.Is(err, gate.ErrNotFound) {
		return nil, err
	}

	now := time.Now().UTC()
	id := in.ID
	if id == "" {
		id = fmt.Sprintf("%s:%s", src, extID)
	}
	name := in.Name
	if name == "" {
		name = extID
	}
	chType := in.ChannelType
	if chType == "" {
		chType = "sse"
	}
	created := &Identity{
		ID:            id,
		Source:        src,
		ExternalID:    extID,
		Name:          name,
		Token:         in.Token,
		Roles:         nonNilSlice(in.Roles),
		ChannelType:   chType,
		ChannelConfig: nonNilStringMap(in.ChannelConfig),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.Upsert(ctx, created); err != nil {
		return nil, err
	}
	return created, nil
}

const selectCols = `id, source, external_id, name, token, roles, channel_type, channel_config, created_at, updated_at`

func (s *Service) GetByID(ctx context.Context, id string) (*Identity, error) {
	return scanIdentity(s.db.QueryRowContext(ctx, `SELECT `+selectCols+` FROM identities WHERE id = ?`, id))
}

func (s *Service) GetByToken(ctx context.Context, token string) (*Identity, error) {
	return scanIdentity(s.db.QueryRowContext(ctx, `SELECT `+selectCols+` FROM identities WHERE token = ?`, token))
}

func (s *Service) GetBySourceExternal(ctx context.Context, source, externalID string) (*Identity, error) {
	return scanIdentity(s.db.QueryRowContext(ctx, `SELECT `+selectCols+` FROM identities WHERE source = ? AND external_id = ?`, source, externalID))
}

func (s *Service) Upsert(ctx context.Context, id *Identity) error {
	roles, tok := id.Roles, id.Token
	if id.keepAuth {
		existing, err := s.GetByID(ctx, id.ID)
		if err != nil {
			return err
		}
		roles, tok = existing.Roles, existing.Token
	}
	src, extID := id.Source, id.ExternalID
	if src == "" {
		src = "local"
	}
	if extID == "" {
		extID = id.ID
	}
	rolesJSON, err := json.Marshal(nonNilSlice(roles))
	if err != nil {
		return err
	}
	chCfgJSON, err := json.Marshal(nonNilStringMap(id.ChannelConfig))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	created := id.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := id.UpdatedAt
	if updated.IsZero() {
		updated = now
	}
	var tokenVal sql.NullString
	if tok != "" {
		tokenVal = sql.NullString{String: tok, Valid: true}
	}
	chType := id.ChannelType
	if chType == "" {
		chType = "sse"
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO identities (id, source, external_id, name, token, roles, channel_type, channel_config, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			source = excluded.source,
			external_id = excluded.external_id,
			name = excluded.name,
			token = excluded.token,
			roles = excluded.roles,
			channel_type = excluded.channel_type,
			channel_config = excluded.channel_config,
			updated_at = excluded.updated_at
	`, id.ID, src, extID, id.Name, tokenVal, string(rolesJSON), chType, string(chCfgJSON),
		created.Format(time.RFC3339Nano), updated.Format(time.RFC3339Nano))
	return err
}

func scanIdentity(row *sql.Row) (*Identity, error) {
	var (
		id         Identity
		tokenVal   sql.NullString
		rolesJSON  string
		chCfgJSON  string
		createdStr string
		updatedStr string
	)
	if err := row.Scan(&id.ID, &id.Source, &id.ExternalID, &id.Name, &tokenVal, &rolesJSON, &id.ChannelType, &chCfgJSON, &createdStr, &updatedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, gate.ErrNotFound
		}
		return nil, err
	}
	if tokenVal.Valid {
		id.Token = tokenVal.String
	}
	_ = json.Unmarshal([]byte(rolesJSON), &id.Roles)
	_ = json.Unmarshal([]byte(chCfgJSON), &id.ChannelConfig)
	if id.ChannelConfig == nil {
		id.ChannelConfig = map[string]string{}
	}
	id.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	id.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return &id, nil
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilStringMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func (s *Service) bindFileToken(ctx context.Context, in *Identity) (*Identity, error) {
	existing, err := s.GetByID(ctx, in.ID)
	if errors.Is(err, gate.ErrNotFound) {
		existing, err = s.GetBySourceExternal(ctx, "local", in.ExternalID)
	}
	if err == nil {
		out := *existing
		out.Roles, out.keepAuth = copyScopes(in.Roles), true
		return &out, nil
	}
	if !errors.Is(err, gate.ErrNotFound) {
		return nil, err
	}
	in.CreatedAt, in.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	return in, s.Upsert(ctx, in)
}
