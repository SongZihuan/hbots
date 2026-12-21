package githubflow

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

const (
	ActionMerge, ActionRelease     = "merge", "release"
	EventPullRequest, EventRelease = "pull_request", "release"
	EventPing, SignatureHeader     = "ping", "X-Hub-Signature-256"
)

type ApprovalStatus string

const (
	StatusPending, StatusApproved  ApprovalStatus = "pending", "approved"
	StatusRejected, StatusExecuted ApprovalStatus = "rejected", "executed"
	StatusFailed, StatusPolling    ApprovalStatus = "failed", "polling"
	StatusSettling                 ApprovalStatus = "settling"
	ReasonPollTimeout                             = "poll_timeout"
	ReasonHumanRejected                           = "human_rejected"
	ReasonMergeFailed                             = "merge_failed"
	ModeRelease                                   = "release"
)

func (s ApprovalStatus) Valid() bool {
	return s == StatusPending || s == StatusApproved || s == StatusRejected || s == StatusExecuted || s == StatusFailed || s == StatusPolling || s == StatusSettling
}

type Repo struct{ Owner, Name string }

func (r Repo) FullName() string {
	if r.Owner == "" || r.Name == "" {
		return ""
	}
	return r.Owner + "/" + r.Name
}
func ParseRepo(full string) (Repo, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(full), "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return Repo{}, fmt.Errorf("%w: invalid repo %q", gate.ErrInvalidState, full)
	}
	return Repo{Owner: owner, Name: name}, nil
}

type ApprovalLock struct {
	Action, Owner, Name, HeadSHA, Environment, ReleaseTag string
	PRNumber                                              int
}

func (l ApprovalLock) Repo() Repo { return Repo{Owner: l.Owner, Name: l.Name} }
func norm(s string) string        { return strings.ToLower(strings.TrimSpace(s)) }
func (l ApprovalLock) DedupKey() string {
	return fmt.Sprintf("%s:%s/%s:%d:%s:%s:%s", strings.TrimSpace(l.Action), norm(l.Owner), norm(l.Name), l.PRNumber, norm(l.HeadSHA), strings.TrimSpace(l.Environment), strings.TrimSpace(l.ReleaseTag))
}

type Event struct {
	DeliveryID, Type, Action, HeadSHA, ReleaseTag string
	Repo                                          Repo
	PRNumber                                      int
}
type FlowRecord struct {
	ID, DedupKey, DeliveryID, Reason                  string
	Requester, MergeMethod, BotTarget, ApproverTarget string
	Approver, Mode                                    string
	AutoSettle                                        bool
	Lock                                              ApprovalLock
	Status                                            ApprovalStatus
	TicketSent                                        bool
	PollDeadline, CreatedAt, UpdatedAt                time.Time
}

func (r *FlowRecord) ReleaseLoop() bool {
	return r != nil && (r.AutoSettle || r.Mode == ModeRelease)
}

func isCommitSHA(s string) bool {
	s = strings.TrimSpace(s)
	_, err := hex.DecodeString(s)
	return (len(s) == 40 || len(s) == 64) && err == nil
}
func MatchSHA(current, expected string) error {
	cur, exp := strings.TrimSpace(current), strings.TrimSpace(expected)
	if exp == "" {
		return fmt.Errorf("%w: missing locked SHA", gate.ErrInvalidState)
	}
	if !strings.EqualFold(cur, exp) {
		return fmt.Errorf("%w: SHA %s does not match approved SHA %s", gate.ErrInvalidState, cur, exp)
	}
	return nil
}
func SignPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
func VerifySignature(secret string, payload []byte, signature string) error {
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("%w: missing webhook secret", gate.ErrUnauthorized)
	}
	rawSig, ok := strings.CutPrefix(strings.TrimSpace(signature), "sha256=")
	if !ok || rawSig == "" {
		return fmt.Errorf("%w: invalid signature format", gate.ErrUnauthorized)
	}
	gotMAC, err := hex.DecodeString(rawSig)
	if err != nil {
		return fmt.Errorf("%w: invalid signature encoding", gate.ErrUnauthorized)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	if !hmac.Equal(gotMAC, mac.Sum(nil)) {
		return fmt.Errorf("%w: signature mismatch", gate.ErrUnauthorized)
	}
	return nil
}
func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asStr(v any) string         { s, _ := v.(string); return s }
func asInt(v any) int            { n, _ := v.(float64); return int(n) }
func ParseEvent(eventType, deliveryID string, payload []byte) (*Event, error) {
	eventType, deliveryID = strings.TrimSpace(eventType), strings.TrimSpace(deliveryID)
	if eventType == "" || deliveryID == "" {
		return nil, fmt.Errorf("%w: missing event type or delivery id", gate.ErrInvalidState)
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("decode webhook payload: %w", err)
	}
	repoMap, pr, rel := asMap(raw["repository"]), asMap(raw["pull_request"]), asMap(raw["release"])
	repo := Repo{Owner: asStr(asMap(repoMap["owner"])["login"]), Name: asStr(repoMap["name"])}
	if repo.FullName() == "" && asStr(repoMap["full_name"]) != "" {
		parsed, err := ParseRepo(asStr(repoMap["full_name"]))
		if err != nil {
			return nil, err
		}
		repo = parsed
	}
	ev := &Event{DeliveryID: deliveryID, Type: eventType, Action: asStr(raw["action"]), Repo: repo, PRNumber: asInt(pr["number"]), HeadSHA: asStr(asMap(pr["head"])["sha"]), ReleaseTag: asStr(rel["tag_name"])}
	if ev.PRNumber == 0 {
		ev.PRNumber = asInt(raw["number"])
	}
	if ev.HeadSHA == "" {
		if sha := strings.TrimSpace(asStr(rel["target_commitish"])); isCommitSHA(sha) {
			ev.HeadSHA = sha
		}
	}
	return ev, nil
}
func AcceptWebhook(secret, signature, eventType, deliveryID string, payload []byte) (*Event, error) {
	if err := VerifySignature(secret, payload, signature); err != nil {
		return nil, err
	}
	return ParseEvent(eventType, deliveryID, payload)
}

type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("githubflow store path is required")
	}
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create githubflow db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	schema := `PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS deliveries (delivery_id TEXT PRIMARY KEY, event_type TEXT NOT NULL, received_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS flows (id TEXT PRIMARY KEY, dedup_key TEXT NOT NULL UNIQUE, payload TEXT NOT NULL);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}
func (s *Store) conn() (*sql.DB, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: githubflow store is closed", gate.ErrInvalidState)
	}
	return s.db, nil
}
func (s *Store) RecordDelivery(ctx context.Context, deliveryID, eventType string) (bool, error) {
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	if deliveryID = strings.TrimSpace(deliveryID); deliveryID == "" {
		return false, fmt.Errorf("%w: missing delivery id", gate.ErrInvalidState)
	}
	res, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO deliveries (delivery_id, event_type, received_at) VALUES (?, ?, ?)`, deliveryID, strings.TrimSpace(eventType), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
func (s *Store) PutFlow(ctx context.Context, rec *FlowRecord) (*FlowRecord, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	if rec == nil || strings.TrimSpace(rec.ID) == "" {
		return nil, fmt.Errorf("%w: flow id is required", gate.ErrInvalidState)
	}
	if rec.DedupKey == "" {
		rec.DedupKey = rec.Lock.DedupKey()
	}
	if rec.Status == "" {
		rec.Status = StatusPending
	}
	if !rec.Status.Valid() {
		return nil, fmt.Errorf("%w: invalid flow status %q", gate.ErrInvalidState, rec.Status)
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	payload, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO flows (id, dedup_key, payload) VALUES (?, ?, ?) ON CONFLICT(dedup_key) DO NOTHING`, rec.ID, rec.DedupKey, string(payload)); err != nil {
		return nil, err
	}
	return s.GetFlowByDedupKey(ctx, rec.DedupKey)
}
func (s *Store) SaveFlowIf(ctx context.Context, rec *FlowRecord, from ApprovalStatus) (bool, error) {
	if rec == nil || strings.TrimSpace(rec.ID) == "" || !rec.Status.Valid() || !from.Valid() {
		return false, fmt.Errorf("%w: flow id and valid status are required", gate.ErrInvalidState)
	}
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var payload string
	if err = tx.QueryRowContext(ctx, `SELECT payload FROM flows WHERE id = ?`, rec.ID).Scan(&payload); errors.Is(err, sql.ErrNoRows) {
		return false, gate.ErrNotFound
	} else if err != nil {
		return false, err
	}
	var cur FlowRecord
	if err := json.Unmarshal([]byte(payload), &cur); err != nil {
		return false, err
	}
	if cur.Status != from {
		return false, nil
	}
	rec.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE flows SET payload = ? WHERE id = ?`, string(raw), rec.ID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
func (s *Store) MarkTicketSentIf(ctx context.Context, id string, from ApprovalStatus) (bool, error) {
	if strings.TrimSpace(id) == "" || !from.Valid() {
		return false, fmt.Errorf("%w: flow id and valid status are required", gate.ErrInvalidState)
	}
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var payload string
	if err = tx.QueryRowContext(ctx, `SELECT payload FROM flows WHERE id = ?`, id).Scan(&payload); errors.Is(err, sql.ErrNoRows) {
		return false, gate.ErrNotFound
	} else if err != nil {
		return false, err
	}
	var rec FlowRecord
	if err := json.Unmarshal([]byte(payload), &rec); err != nil {
		return false, err
	}
	if rec.Status != from {
		return false, nil
	}
	rec.TicketSent, rec.UpdatedAt = true, time.Now().UTC()
	raw, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE flows SET payload = ? WHERE id = ?`, string(raw), id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
func (s *Store) ListFlows(ctx context.Context) ([]*FlowRecord, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT payload FROM flows`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*FlowRecord
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var rec FlowRecord
		if err := json.Unmarshal([]byte(payload), &rec); err != nil {
			return nil, err
		}
		out = append(out, &rec)
	}
	return out, rows.Err()
}
func (s *Store) GetFlow(ctx context.Context, id string) (*FlowRecord, error) {
	return s.lookup(ctx, `SELECT payload FROM flows WHERE id = ?`, id)
}
func (s *Store) GetFlowByDedupKey(ctx context.Context, key string) (*FlowRecord, error) {
	return s.lookup(ctx, `SELECT payload FROM flows WHERE dedup_key = ?`, key)
}
func (s *Store) lookup(ctx context.Context, query, arg string) (*FlowRecord, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	var payload string
	if err = db.QueryRowContext(ctx, query, arg).Scan(&payload); errors.Is(err, sql.ErrNoRows) {
		return nil, gate.ErrNotFound
	} else if err != nil {
		return nil, err
	}
	var rec FlowRecord
	return &rec, json.Unmarshal([]byte(payload), &rec)
}
func (s *Store) UpdateFlowStatus(ctx context.Context, id string, status ApprovalStatus, reason string) error {
	_, err := s.casFlow(ctx, id, "", status, reason)
	return err
}
func (s *Store) UpdateFlowIf(ctx context.Context, id string, from, to ApprovalStatus, reason string) (bool, error) {
	if !from.Valid() {
		return false, fmt.Errorf("%w: invalid flow status %q", gate.ErrInvalidState, from)
	}
	return s.casFlow(ctx, id, from, to, reason)
}
func (s *Store) casFlow(ctx context.Context, id string, from, to ApprovalStatus, reason string) (bool, error) {
	if !to.Valid() {
		return false, fmt.Errorf("%w: invalid flow status %q", gate.ErrInvalidState, to)
	}
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var payload string
	if err = tx.QueryRowContext(ctx, `SELECT payload FROM flows WHERE id = ?`, id).Scan(&payload); errors.Is(err, sql.ErrNoRows) {
		return false, gate.ErrNotFound
	} else if err != nil {
		return false, err
	}
	var rec FlowRecord
	if err := json.Unmarshal([]byte(payload), &rec); err != nil {
		return false, err
	}
	if !rec.Status.Valid() {
		return false, fmt.Errorf("%w: invalid stored flow status %q", gate.ErrInvalidState, rec.Status)
	}
	if from != "" && rec.Status != from {
		return false, nil
	}
	rec.Status, rec.Reason, rec.UpdatedAt = to, reason, time.Now().UTC()
	raw, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE flows SET payload = ? WHERE id = ?`, string(raw), id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
