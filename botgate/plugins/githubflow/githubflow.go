package githubflowbinding

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	ghsvc "github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
)

const (
	eventCIPassed = "githubflow.ci_passed"
	eventPRChange = "githubflow.pr_changed"
)

// Binding is a thin BotGate plugin adapter wrapping pkg/services/githubflow.
// GitHub tokens enter steps only as SecretRef markers and are unwrapped immediately
// before outbound HTTP I/O.
type Binding struct {
	cfg    Config
	client *ghsvc.Client
	db     *sql.DB

	mu       sync.Mutex
	gate     gate.Gate
	tokens   map[string]string
	polls    map[string]*ghsvc.PollState
	resolver plugin.ValueResolver
	execs    map[string]plugin.StepExecutor
}

var _ plugin.Plugin = (*Binding)(nil)

// Config holds GitHubFlow plugin configuration.
type Config struct {
	DBPath       string        `koanf:"db_path" json:"db_path" yaml:"db_path"`
	APIBaseURL   string        `koanf:"api_base_url" json:"api_base_url" yaml:"api_base_url"`
	PollInterval time.Duration `koanf:"poll_interval" json:"poll_interval" yaml:"poll_interval"`
	EmitPipeline string        `koanf:"emit_pipeline" json:"emit_pipeline" yaml:"emit_pipeline"`
	EmitToken    string        `koanf:"emit_token" json:"emit_token" yaml:"emit_token"`
	EnvPrefix    string        `koanf:"env_prefix" json:"env_prefix" yaml:"env_prefix"`
}

// DefaultConfig returns default GitHubFlow plugin configuration.
func DefaultConfig() Config {
	return Config{
		DBPath:       "./data/githubflow.db",
		PollInterval: 15 * time.Second,
		EmitPipeline: "githubflow.emit",
	}
}

// Validate checks GitHubFlow plugin configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.PollInterval < 0 {
		return fmt.Errorf("poll_interval must be >= 0, got %s", c.PollInterval)
	}
	return nil
}

// NewWithConfig creates a GitHubFlow Binding. httpClient may be nil.
func NewWithConfig(cfg Config, httpClient *http.Client) *Binding {
	return New(cfg, ghsvc.New(cfg.APIBaseURL, httpClient))
}

// New creates a GitHubFlow Binding from Config and an optional service client.
func New(cfg Config, client *ghsvc.Client) *Binding {
	def := DefaultConfig()
	if cfg.DBPath == "" {
		cfg.DBPath = def.DBPath
	}
	if cfg.EmitPipeline == "" {
		cfg.EmitPipeline = def.EmitPipeline
	}
	if client == nil {
		client = ghsvc.New(cfg.APIBaseURL, nil)
	}
	b := &Binding{
		cfg:    cfg,
		client: client,
		tokens: make(map[string]string),
		polls:  make(map[string]*ghsvc.PollState),
		execs:  make(map[string]plugin.StepExecutor),
	}
	for _, stepType := range []string{
		"githubflow.pr",
		"githubflow.ci",
		"githubflow.poll",
		"githubflow.approval_params",
		"githubflow.watch",
		"githubflow.merge",
		"githubflow.release",
	} {
		b.execs[stepType] = &stepExec{binding: b, stepType: stepType}
	}
	return b
}

func (b *Binding) Name() string { return "githubflow" }

// Open opens githubflow.db if needed.
func (b *Binding) Open() error {
	if b.db != nil {
		return nil
	}
	if b.cfg.DBPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(b.cfg.DBPath), 0o755); err != nil {
			return fmt.Errorf("create githubflow db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", b.cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open githubflow sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return err
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS watches (
	id            TEXT PRIMARY KEY,
	owner         TEXT NOT NULL,
	repo          TEXT NOT NULL,
	number        INTEGER NOT NULL,
	event         TEXT NOT NULL,
	match_key     TEXT NOT NULL,
	secret_ns     TEXT NOT NULL DEFAULT '',
	secret_key    TEXT NOT NULL,
	runner_token  TEXT NOT NULL DEFAULT '',
	last_ci_state TEXT NOT NULL DEFAULT '',
	last_head_sha TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL
);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return err
	}
	b.db = db
	return nil
}

// Close closes githubflow.db.
func (b *Binding) Close() error {
	if b.db == nil {
		return nil
	}
	err := b.db.Close()
	b.db = nil
	return err
}

// Executor returns a registered step executor (for tests).
func (b *Binding) Executor(stepType string) plugin.StepExecutor {
	return b.execs[stepType]
}

// SetHostGate injects the Gate used to emit wakeup pipelines.
func (b *Binding) SetHostGate(g gate.Gate) {
	b.mu.Lock()
	b.gate = g
	b.mu.Unlock()
}

// SetSecretResolver injects a resolver used by the background poller after restart.
func (b *Binding) SetSecretResolver(r plugin.ValueResolver) {
	b.mu.Lock()
	b.resolver = r
	b.mu.Unlock()
}

func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.Open(); err != nil {
		return err
	}
	for _, exec := range b.execs {
		r.RegisterStep(exec)
	}
	r.AddBackground("githubflow-poller", b.runLoop)
	return nil
}

func (b *Binding) runLoop(ctx context.Context, host plugin.Host) error {
	if host != nil {
		b.SetHostGate(host.Gate())
	}
	defer func() { _ = b.Close() }()

	interval := b.cfg.PollInterval
	if interval <= 0 {
		<-ctx.Done()
		return nil
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := b.PollOnce(ctx); err != nil {
				log.Printf("[githubflow] poll error: %v", err)
			}
		}
	}
}

type watchRow struct {
	ID          string
	Owner       string
	Repo        string
	Number      int
	Event       string
	MatchKey    string
	SecretNS    string
	SecretKey   string
	RunnerToken string
	LastCIState string
	LastHeadSHA string
}

// PollOnce conditionally polls every registered watch and emits wakeup events on change.
func (b *Binding) PollOnce(ctx context.Context) error {
	if err := b.Open(); err != nil {
		return err
	}
	watches, err := b.listWatches(ctx)
	if err != nil {
		return err
	}
	for _, w := range watches {
		if err := b.pollWatch(ctx, w); err != nil {
			log.Printf("[githubflow] watch %s poll error: %v", w.ID, err)
		}
	}
	return nil
}

func (b *Binding) pollWatch(ctx context.Context, w watchRow) error {
	token, err := b.tokenForWatch(ctx, w)
	if err != nil {
		return err
	}
	state := b.pollState("watch:" + w.ID)
	result, err := b.client.Poll(ctx, token, w.Owner, w.Repo, w.Number, state)
	if err != nil {
		return err
	}

	changedSHA := w.LastHeadSHA != "" && w.LastHeadSHA != result.PR.HeadSHA
	firstSnapshot := w.LastCIState == "" && w.LastHeadSHA == ""
	ciPassedNow := result.CI.Passed && (firstSnapshot || w.LastCIState != ghsvc.CISuccess || w.LastHeadSHA != result.PR.HeadSHA)
	wantPR := w.Event == eventPRChange && changedSHA
	ciEvent := w.Event
	if ciEvent == "" {
		ciEvent = eventCIPassed
	}
	wantCI := w.Event != eventPRChange && ciPassedNow

	if wantPR {
		if err := b.emit(ctx, eventPRChange, w.MatchKey, w.RunnerToken, map[string]any{
			"owner":    w.Owner,
			"repo":     w.Repo,
			"number":   w.Number,
			"head_sha": result.PR.HeadSHA,
			"state":    result.PR.State,
		}); err != nil {
			return err
		}
	}
	if wantCI {
		if err := b.emit(ctx, ciEvent, w.MatchKey, w.RunnerToken, map[string]any{
			"owner":    w.Owner,
			"repo":     w.Repo,
			"number":   w.Number,
			"head_sha": result.PR.HeadSHA,
			"ci_state": result.CI.State,
			"passed":   result.CI.Passed,
		}); err != nil {
			return err
		}
	}
	return b.updateWatchSnapshot(ctx, w.ID, result.CI.State, result.PR.HeadSHA)
}

func (b *Binding) emit(ctx context.Context, event, matchKey, runnerToken string, payload map[string]any) error {
	b.mu.Lock()
	g := b.gate
	pipeline := b.cfg.EmitPipeline
	emitToken := b.cfg.EmitToken
	b.mu.Unlock()
	if g == nil {
		return fmt.Errorf("gate not ready for event %s", event)
	}
	req := gate.ExecuteRequest{
		PipelineName: pipeline,
		Inputs: map[string]any{
			"event":     event,
			"match_key": matchKey,
			"payload":   payload,
		},
	}
	token := emitToken
	if token == "" {
		token = runnerToken
	}
	if token != "" {
		req.Secrets = map[string]string{"token": token}
	}
	if _, err := g.Command(ctx, req); err != nil {
		return fmt.Errorf("emit pipeline %s: %w", pipeline, err)
	}
	return nil
}

func (b *Binding) pollState(key string) *ghsvc.PollState {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.polls[key]
	if !ok {
		st = ghsvc.NewPollState()
		b.polls[key] = st
	}
	return st
}

func (b *Binding) tokenForWatch(ctx context.Context, w watchRow) (string, error) {
	b.mu.Lock()
	if tok := b.tokens[w.ID]; tok != "" {
		b.mu.Unlock()
		return tok, nil
	}
	resolver := b.resolver
	b.mu.Unlock()
	if resolver != nil {
		tok, err := resolver.Get(ctx, w.SecretNS, w.SecretKey)
		if err == nil && tok != "" {
			b.mu.Lock()
			b.tokens[w.ID] = tok
			b.mu.Unlock()
			return tok, nil
		}
	}
	if w.SecretNS == "" || w.SecretNS == "env" {
		if tok, ok := os.LookupEnv(b.cfg.EnvPrefix + w.SecretKey); ok && tok != "" {
			return tok, nil
		}
	}
	return "", fmt.Errorf("github token unavailable for watch %s (%s)", w.ID, plugin.SecretRef{Namespace: w.SecretNS, Key: w.SecretKey}.Redacted())
}

func (b *Binding) listWatches(ctx context.Context) ([]watchRow, error) {
	rows, err := b.db.QueryContext(ctx, `
		SELECT id, owner, repo, number, event, match_key, secret_ns, secret_key, runner_token, last_ci_state, last_head_sha
		FROM watches ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []watchRow
	for rows.Next() {
		var w watchRow
		if err := rows.Scan(&w.ID, &w.Owner, &w.Repo, &w.Number, &w.Event, &w.MatchKey, &w.SecretNS, &w.SecretKey, &w.RunnerToken, &w.LastCIState, &w.LastHeadSHA); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (b *Binding) insertWatch(ctx context.Context, w watchRow) error {
	_, err := b.db.ExecContext(ctx, `
		INSERT INTO watches (id, owner, repo, number, event, match_key, secret_ns, secret_key, runner_token, last_ci_state, last_head_sha, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.Owner, w.Repo, w.Number, w.Event, w.MatchKey, w.SecretNS, w.SecretKey, w.RunnerToken, w.LastCIState, w.LastHeadSHA, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (b *Binding) updateWatchSnapshot(ctx context.Context, id, ciState, sha string) error {
	_, err := b.db.ExecContext(ctx, `UPDATE watches SET last_ci_state = ?, last_head_sha = ? WHERE id = ?`, ciState, sha, id)
	return err
}

type stepExec struct {
	binding  *Binding
	stepType string
}

func (e *stepExec) Type() string { return e.stepType }

func (e *stepExec) Capabilities() plugin.StepCapabilities {
	readOnly := e.stepType == "githubflow.pr" ||
		e.stepType == "githubflow.ci" ||
		e.stepType == "githubflow.poll" ||
		e.stepType == "githubflow.approval_params"
	return plugin.StepCapabilities{ReadOnly: readOnly, Modes: plugin.StepBoth}
}

func (e *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	token, ref, err := resolveToken(ctx, step.Config["token"], state)
	if err != nil {
		return nil, err
	}
	owner, _ := step.Config["owner"].(string)
	repo, _ := step.Config["repo"].(string)
	number := asInt(step.Config["number"])
	if owner == "" || repo == "" {
		return nil, fmt.Errorf("%s requires owner and repo", e.stepType)
	}

	switch e.stepType {
	case "githubflow.pr":
		if number <= 0 {
			return nil, fmt.Errorf("githubflow.pr requires number")
		}
		pr, err := e.binding.client.GetPR(ctx, token, owner, repo, number)
		if err != nil {
			return nil, err
		}
		return prMap(pr), nil

	case "githubflow.ci":
		sha, _ := step.Config["sha"].(string)
		if sha == "" {
			if number <= 0 {
				return nil, fmt.Errorf("githubflow.ci requires number or sha")
			}
			pr, err := e.binding.client.GetPR(ctx, token, owner, repo, number)
			if err != nil {
				return nil, err
			}
			sha = pr.HeadSHA
		}
		ci, err := e.binding.client.GetCI(ctx, token, owner, repo, sha)
		if err != nil {
			return nil, err
		}
		return ciMap(ci), nil

	case "githubflow.poll":
		if number <= 0 {
			return nil, fmt.Errorf("githubflow.poll requires number")
		}
		result, err := e.binding.client.Poll(ctx, token, owner, repo, number, e.binding.pollState(fmt.Sprintf("step:%s/%s#%d", owner, repo, number)))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"not_modified": result.NotModified,
			"pr":           prMap(&result.PR),
			"ci":           ciMap(&result.CI),
			"head_sha":     result.PR.HeadSHA,
			"passed":       result.CI.Passed,
		}, nil

	case "githubflow.approval_params":
		if number <= 0 {
			return nil, fmt.Errorf("githubflow.approval_params requires number")
		}
		action, _ := step.Config["action"].(string)
		envName, _ := step.Config["environment"].(string)
		lock, err := e.binding.client.BuildApprovalLock(ctx, token, owner, repo, number, action, envName)
		if err != nil {
			return nil, err
		}
		fields := map[string]any{}
		for k, v := range lock.Fields {
			fields[k] = v
		}
		return map[string]any{
			"action":      lock.Action,
			"repo":        lock.Repo,
			"owner":       lock.Owner,
			"name":        lock.Name,
			"pr_number":   lock.PRNumber,
			"head_sha":    lock.HeadSHA,
			"environment": lock.Environment,
			"fields":      fields,
		}, nil

	case "githubflow.watch":
		if number <= 0 {
			return nil, fmt.Errorf("githubflow.watch requires number")
		}
		if err := e.binding.Open(); err != nil {
			return nil, err
		}
		event, _ := step.Config["event"].(string)
		if event == "" {
			event = eventCIPassed
		}
		if !strings.HasPrefix(event, "githubflow.") {
			return nil, fmt.Errorf("githubflow.watch event must start with githubflow")
		}
		matchKey := fmt.Sprintf("%s/%s#%d", owner, repo, number)
		id := fmt.Sprintf("ghw_%d", time.Now().UnixNano())
		runnerToken := ""
		if state != nil && state.Secrets != nil {
			if tok, tokErr := state.Secrets.Get(ctx, "runner", "token"); tokErr == nil {
				runnerToken = tok
			}
		}
		row := watchRow{
			ID:          id,
			Owner:       owner,
			Repo:        repo,
			Number:      number,
			Event:       event,
			MatchKey:    matchKey,
			SecretNS:    ref.Namespace,
			SecretKey:   ref.Key,
			RunnerToken: runnerToken,
		}
		if err := e.binding.insertWatch(ctx, row); err != nil {
			return nil, err
		}
		e.binding.mu.Lock()
		e.binding.tokens[id] = token
		e.binding.mu.Unlock()
		return map[string]any{
			"watch_id":  id,
			"event":     event,
			"match_key": matchKey,
			"owner":     owner,
			"repo":      repo,
			"number":    number,
		}, nil

	case "githubflow.merge":
		if number <= 0 {
			return nil, fmt.Errorf("githubflow.merge requires number")
		}
		expected, _ := step.Config["expected_sha"].(string)
		method, _ := step.Config["merge_method"].(string)
		res, err := e.binding.client.MergePR(ctx, token, owner, repo, number, expected, method)
		if err != nil {
			return nil, err
		}
		return map[string]any{"merged": res.Merged, "sha": res.SHA, "message": res.Message}, nil

	case "githubflow.release":
		tag, _ := step.Config["tag_name"].(string)
		name, _ := step.Config["name"].(string)
		body, _ := step.Config["body"].(string)
		expected, _ := step.Config["expected_sha"].(string)
		target, _ := step.Config["target_commitish"].(string)
		rel, err := e.binding.client.CreateRelease(ctx, token, owner, repo, ghsvc.ReleaseRequest{
			TagName:         tag,
			Name:            name,
			Body:            body,
			TargetCommitish: target,
			ExpectedSHA:     expected,
			PRNumber:        number,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"id":               rel.ID,
			"tag_name":         rel.TagName,
			"name":             rel.Name,
			"target_commitish": rel.TargetCommitish,
			"html_url":         rel.HTMLURL,
		}, nil

	default:
		return nil, fmt.Errorf("unknown githubflow step %q", e.stepType)
	}
}

func resolveToken(ctx context.Context, raw any, state *plugin.StepState) (string, plugin.SecretRef, error) {
	ref, ok := secretRefFrom(raw)
	if !ok {
		return "", plugin.SecretRef{}, fmt.Errorf("github token must be a SecretRef")
	}
	if state == nil || state.Secrets == nil {
		return "", ref, fmt.Errorf("secret resolver not configured for %s", ref.Redacted())
	}
	resolved, err := plugin.ResolveSecrets(ctx, raw, state.Secrets)
	if err != nil {
		return "", ref, err
	}
	token, _ := resolved.(string)
	if token == "" {
		return "", ref, fmt.Errorf("empty github token for %s", ref.Redacted())
	}
	return token, ref, nil
}

func secretRefFrom(raw any) (plugin.SecretRef, bool) {
	switch v := raw.(type) {
	case plugin.SecretRef:
		return v, v.Key != ""
	case map[string]any:
		marker, ok := v[plugin.SecretMarkerKey]
		if !ok {
			return plugin.SecretRef{}, false
		}
		m, ok := marker.(map[string]any)
		if !ok {
			return plugin.SecretRef{}, false
		}
		ns, _ := m["ns"].(string)
		key, _ := m["key"].(string)
		if key == "" {
			return plugin.SecretRef{}, false
		}
		return plugin.SecretRef{Namespace: ns, Key: key}, true
	default:
		return plugin.SecretRef{}, false
	}
}

func prMap(pr *ghsvc.PR) map[string]any {
	return map[string]any{
		"owner":    pr.Owner,
		"repo":     pr.Repo,
		"number":   pr.Number,
		"state":    pr.State,
		"merged":   pr.Merged,
		"title":    pr.Title,
		"head_sha": pr.HeadSHA,
		"head_ref": pr.HeadRef,
		"base_ref": pr.BaseRef,
		"html_url": pr.HTMLURL,
	}
}

func ciMap(ci *ghsvc.CIVerdict) map[string]any {
	checks := make([]map[string]any, 0, len(ci.Checks))
	for _, c := range ci.Checks {
		checks = append(checks, map[string]any{
			"name":       c.Name,
			"status":     c.Status,
			"conclusion": c.Conclusion,
		})
	}
	return map[string]any{
		"sha":          ci.SHA,
		"state":        ci.State,
		"passed":       ci.Passed,
		"checks":       checks,
		"check_count":  ci.CheckCount,
		"status_count": ci.StatusCount,
		"combined":     ci.Combined.State,
	}
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}
