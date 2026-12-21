package githubflowbinding

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
	ghsvc "github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
)

type Binding struct {
	cfg    Config
	mu     sync.Mutex
	store  *ghsvc.Store
	closed bool
	client *ghsvc.Client
	gate   gate.Gate
	inbox  *channelsvc.Service
	tokens sync.Map
	wake   chan struct{}
}

type Config struct {
	DBPath         string        `koanf:"db_path" json:"db_path" yaml:"db_path"`
	APIBaseURL     string        `koanf:"api_base_url" json:"api_base_url" yaml:"api_base_url"`
	PollInterval   time.Duration `koanf:"poll_interval" json:"poll_interval" yaml:"poll_interval"`
	PollTimeout    time.Duration `koanf:"poll_timeout" json:"poll_timeout" yaml:"poll_timeout"`
	ApproverTarget string        `koanf:"approver_target" json:"approver_target" yaml:"approver_target"`
	NotifyDBPath   string        `koanf:"notify_db_path" json:"notify_db_path" yaml:"notify_db_path"`
}

func DefaultConfig() Config {
	return Config{DBPath: "./data/githubflow.db", PollInterval: 15 * time.Second, PollTimeout: 30 * time.Minute, ApproverTarget: "human-approver", NotifyDBPath: "./data/notify.db"}
}
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if c.PollInterval < 0 || c.PollTimeout < 0 {
		return fmt.Errorf("poll_interval and poll_timeout must be >= 0")
	}
	return nil
}
func NewWithConfig(cfg Config, hc *http.Client) *Binding {
	def := DefaultConfig()
	if strings.TrimSpace(cfg.DBPath) == "" {
		cfg.DBPath = def.DBPath
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = def.PollInterval
	}
	if cfg.PollTimeout <= 0 {
		cfg.PollTimeout = def.PollTimeout
	}
	if strings.TrimSpace(cfg.ApproverTarget) == "" {
		cfg.ApproverTarget = def.ApproverTarget
	}
	if strings.TrimSpace(cfg.NotifyDBPath) == "" {
		cfg.NotifyDBPath = def.NotifyDBPath
	}
	return &Binding{cfg: cfg, client: ghsvc.NewClient(cfg.APIBaseURL, hc), inbox: channelsvc.New(cfg.NotifyDBPath), wake: make(chan struct{}, 1)}
}
func (b *Binding) Name() string { return "githubflow" }
func (b *Binding) Register(r plugin.Registrar) error {
	if err := b.open(); err != nil {
		return err
	}
	for _, t := range []string{"githubflow.accept", "githubflow.lock", "githubflow.approve", "githubflow.reject", "githubflow.get", "githubflow.pr", "githubflow.ci", "githubflow.snapshot", "githubflow.checks", "githubflow.verify_ready", "githubflow.execute", "githubflow.release", "githubflow.settle"} {
		r.RegisterStep(&stepExec{b, t})
	}
	r.AddBackground("githubflow-release-poller", b.runPoller)
	return nil
}
func (b *Binding) open() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return fmt.Errorf("%w: githubflow store is closed", gate.ErrInvalidState)
	}
	if b.store != nil {
		return nil
	}
	st, err := ghsvc.OpenStore(b.cfg.DBPath)
	if err == nil {
		b.store = st
	}
	return err
}
func (b *Binding) close() (err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.store != nil {
		err, b.store = b.store.Close(), nil
	}
	if b.inbox != nil {
		if closeErr := b.inbox.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}

type stepExec struct {
	b *Binding
	t string
}

func (e *stepExec) Type() string { return e.t }
func (e *stepExec) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{ReadOnly: e.t == "githubflow.get" || e.t == "githubflow.pr" || e.t == "githubflow.ci" || e.t == "githubflow.snapshot" || e.t == "githubflow.checks" || e.t == "githubflow.verify_ready", Modes: plugin.StepBoth}
}
func (e *stepExec) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	if err := e.b.open(); err != nil {
		return nil, err
	}
	switch e.t {
	case "githubflow.accept":
		return e.accept(ctx, step, state)
	case "githubflow.lock":
		return e.lock(ctx, step, state)
	case "githubflow.approve":
		return e.transition(ctx, step, state, ghsvc.StatusApproved)
	case "githubflow.reject":
		return e.transition(ctx, step, state, ghsvc.StatusRejected)
	case "githubflow.get":
		id, err := flowID(step, state)
		if err != nil {
			return nil, err
		}
		rec, err := e.b.store.GetFlow(ctx, id)
		if err != nil {
			return nil, err
		}
		return flowOut(rec), nil
	case "githubflow.pr", "githubflow.ci", "githubflow.snapshot", "githubflow.checks", "githubflow.verify_ready":
		return e.query(ctx, step, state)
	case "githubflow.execute":
		return e.execute(ctx, step, state)
	case "githubflow.release":
		return e.release(ctx, step, state)
	case "githubflow.settle":
		return e.settle(ctx, step, state)
	}
	return nil, fmt.Errorf("unknown githubflow step %q", e.t)
}
func (e *stepExec) accept(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	secret, err := resolveSecret(ctx, first(step, state, "secret"), state, true)
	if err != nil {
		return nil, err
	}
	payload, err := payloadBytes(first(step, state, "payload"))
	if err != nil {
		return nil, err
	}
	ev, err := ghsvc.AcceptWebhook(secret, str(first(step, state, "signature")), str(first(step, state, "event")), str(first(step, state, "delivery_id")), payload)
	if err != nil {
		return nil, err
	}
	inserted, err := e.b.store.RecordDelivery(ctx, ev.DeliveryID, ev.Type)
	if err != nil {
		return nil, err
	}
	return map[string]any{"delivery_id": ev.DeliveryID, "event": ev.Type, "action": ev.Action, "owner": ev.Repo.Owner, "repo": ev.Repo.Name, "full_name": ev.Repo.FullName(), "pr_number": ev.PRNumber, "head_sha": ev.HeadSHA, "release_tag": ev.ReleaseTag, "duplicate": !inserted}, nil
}
func (e *stepExec) lock(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	repo, err := repoOf(step, state)
	if err != nil {
		return nil, err
	}
	action, sha := str(first(step, state, "action")), str(first(step, state, "head_sha"))
	lock := ghsvc.ApprovalLock{Action: action, Owner: repo.Owner, Name: repo.Name, HeadSHA: sha, Environment: str(first(step, state, "environment")), ReleaseTag: str(first(step, state, "release_tag")), PRNumber: asInt(first(step, state, "pr_number"))}
	if (action != ghsvc.ActionMerge && action != ghsvc.ActionRelease) || sha == "" || (action == ghsvc.ActionMerge && lock.PRNumber <= 0) || (action == ghsvc.ActionRelease && lock.ReleaseTag == "") {
		return nil, fmt.Errorf("%w: lock requires action, head_sha, and merge pr_number or release_tag", gate.ErrInvalidState)
	}
	id := str(first(step, state, "flow_id"))
	if id == "" {
		id = fmt.Sprintf("ghf_%d", time.Now().UnixNano())
	}
	rec, err := e.b.store.PutFlow(ctx, &ghsvc.FlowRecord{ID: id, DeliveryID: str(first(step, state, "delivery_id")), Lock: lock, Status: ghsvc.StatusPending})
	if err != nil {
		return nil, err
	}
	return flowOut(rec), nil
}
func (e *stepExec) transition(ctx context.Context, step gate.StepSpec, state *plugin.StepState, to ghsvc.ApprovalStatus) (map[string]any, error) {
	id, err := flowID(step, state)
	if err != nil {
		return nil, err
	}
	ok, err := e.b.store.UpdateFlowIf(ctx, id, ghsvc.StatusPending, to, str(first(step, state, "reason")))
	if err != nil {
		return nil, err
	}
	rec, err := e.b.store.GetFlow(ctx, id)
	if err != nil {
		return nil, err
	}
	if ok && to == ghsvc.StatusApproved && state != nil && state.Vars != nil {
		if actor, _ := state.Vars.Get(ctx, "runner", "actor_id"); actor != "" && rec.Approver == "" {
			rec.Approver = actor
			_, _ = e.b.store.SaveFlowIf(ctx, rec, ghsvc.StatusApproved)
			rec, _ = e.b.store.GetFlow(ctx, id)
		}
	}
	if !ok && rec.Status != to {
		if to == ghsvc.StatusApproved && rec.ReleaseLoop() && (rec.Status == ghsvc.StatusExecuted || rec.Status == ghsvc.StatusSettling || rec.Status == ghsvc.StatusFailed) {
			return flowOut(rec), nil
		}
		return nil, fmt.Errorf("%w: flow %s is %s", gate.ErrInvalidState, id, rec.Status)
	}
	return flowOut(rec), nil
}
func (e *stepExec) query(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	token, err := resolveSecret(ctx, first(step, state, "token"), state, false)
	if err != nil {
		return nil, err
	}
	repo, err := repoOf(step, state)
	if err != nil {
		return nil, err
	}
	n := asInt(first(step, state, "pr_number"))
	sha := str(first(step, state, "head_sha"))
	if e.t == "githubflow.checks" && sha != "" {
		st, err := e.b.client.GetChecks(ctx, token, repo.Owner, repo.Name, sha)
		if err != nil {
			return nil, err
		}
		out := checksOut(st)
		if n > 0 {
			pr, err := e.b.client.GetPR(ctx, token, repo.Owner, repo.Name, n)
			if err != nil {
				return nil, err
			}
			out["pr"] = prOut(pr)
		}
		return out, nil
	}
	if n <= 0 {
		return nil, fmt.Errorf("%w: pr_number is required", gate.ErrInvalidState)
	}
	if e.t == "githubflow.pr" || e.t == "githubflow.snapshot" {
		pr, err := e.b.client.GetPR(ctx, token, repo.Owner, repo.Name, n)
		if err != nil {
			return nil, err
		}
		return prOut(pr), nil
	}
	if e.t == "githubflow.verify_ready" {
		expected := str(first(step, state, "expected_head_sha"))
		if expected == "" {
			expected = sha
		}
		got, err := e.b.client.VerifyReady(ctx, token, repo.Owner, repo.Name, n, expected)
		if err != nil {
			return nil, err
		}
		return readyOut(got), nil
	}
	pr, st, err := e.b.client.GetPRChecks(ctx, token, repo.Owner, repo.Name, n)
	if err != nil {
		return nil, err
	}
	out := checksOut(st)
	out["pr"] = prOut(pr)
	return out, nil
}
func (e *stepExec) execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	token, err := resolveSecret(ctx, first(step, state, "token"), state, true)
	if err != nil {
		return nil, err
	}
	id, err := flowID(step, state)
	if err != nil {
		return nil, err
	}
	rec, err := ghsvc.ExecuteApproved(ctx, e.b.store, e.b.client, token, id, str(first(step, state, "merge_method")))
	if err != nil {
		return nil, err
	}
	return flowOut(rec), nil
}
func resolveSecret(ctx context.Context, raw any, state *plugin.StepState, required bool) (string, error) {
	if raw == nil && !required {
		return "", nil
	}
	if raw == nil {
		return "", fmt.Errorf("%w: secret ref is required", gate.ErrUnauthorized)
	}
	if _, ok := raw.(string); ok {
		return "", fmt.Errorf("%w: secrets must be SecretRef markers", gate.ErrUnauthorized)
	}
	var resolver plugin.ValueResolver
	if state != nil {
		resolver = state.Secrets
	}
	resolved, err := plugin.ResolveSecrets(ctx, raw, resolver)
	val, ok := resolved.(string)
	if err == nil && required && (!ok || val == "") {
		err = fmt.Errorf("%w: empty secret", gate.ErrUnauthorized)
	}
	return val, err
}
func repoOf(step gate.StepSpec, state *plugin.StepState) (ghsvc.Repo, error) {
	owner, name, repo := str(step.Config["owner"]), str(step.Config["name"]), str(step.Config["repo"])
	if owner != "" || name != "" || repo != "" {
		if strings.Contains(repo, "/") || (owner != "" && name != "") {
			return resolveRepo(owner, name, repo)
		}
		if state != nil {
			if owner == "" {
				owner = str(state.Inputs["owner"])
			}
			if name == "" {
				name = str(state.Inputs["name"])
			}
			if repo == "" {
				repo = str(state.Inputs["repo"])
			}
		}
		return resolveRepo(owner, name, repo)
	}
	if state != nil {
		return resolveRepo(str(state.Inputs["owner"]), str(state.Inputs["name"]), str(state.Inputs["repo"]))
	}
	return resolveRepo("", "", "")
}
func resolveRepo(owner, name, repo string) (ghsvc.Repo, error) {
	if name == "" && repo != "" && !strings.Contains(repo, "/") {
		name = repo
	}
	if strings.Contains(repo, "/") {
		parsed, err := ghsvc.ParseRepo(repo)
		if err != nil {
			return ghsvc.Repo{}, err
		}
		if (owner != "" && !strings.EqualFold(owner, parsed.Owner)) || (name != "" && !strings.EqualFold(name, parsed.Name)) {
			return ghsvc.Repo{}, fmt.Errorf("%w: repo %q conflicts with owner/name", gate.ErrInvalidState, repo)
		}
		return parsed, nil
	}
	return ghsvc.ParseRepo(owner + "/" + name)
}
func flowID(step gate.StepSpec, state *plugin.StepState) (string, error) {
	if id := str(first(step, state, "flow_id")); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("%w: flow_id is required", gate.ErrInvalidState)
}
func first(step gate.StepSpec, state *plugin.StepState, key string) any {
	if step.Config[key] != nil {
		return step.Config[key]
	}
	if state != nil {
		return state.Inputs[key]
	}
	return nil
}

func payloadBytes(v any) ([]byte, error) {
	switch p := v.(type) {
	case []byte:
		return p, nil
	case string:
		return []byte(p), nil
	}
	return nil, fmt.Errorf("%w: payload must be the raw webhook body", gate.ErrInvalidState)
}
func flowOut(rec *ghsvc.FlowRecord) map[string]any {
	return map[string]any{"flow_id": rec.ID, "status": string(rec.Status), "reason": rec.Reason, "dedup_key": rec.DedupKey, "action": rec.Lock.Action, "owner": rec.Lock.Owner, "repo": rec.Lock.Name, "pr_number": rec.Lock.PRNumber, "head_sha": rec.Lock.HeadSHA, "environment": rec.Lock.Environment, "release_tag": rec.Lock.ReleaseTag, "merge_method": rec.MergeMethod, "bot_target": rec.BotTarget, "approver_target": rec.ApproverTarget, "requester": rec.Requester, "approver": rec.Approver, "mode": rec.Mode, "auto_settle": rec.AutoSettle}
}
func prOut(pr *ghsvc.PR) map[string]any {
	var mergeable any
	if pr.Mergeable != nil {
		mergeable = *pr.Mergeable
	}
	return map[string]any{"owner": pr.Owner, "repo": pr.Name, "number": pr.Number, "state": pr.State, "draft": pr.Draft, "merged": pr.Merged, "title": pr.Title, "head_sha": pr.HeadSHA, "head_ref": pr.HeadRef, "base_ref": pr.BaseRef, "html_url": pr.HTMLURL, "merge_sha": pr.MergeSHA, "changed_files": pr.ChangedFiles, "additions": pr.Additions, "deletions": pr.Deletions, "mergeable": mergeable, "mergeable_state": pr.MergeableState}
}
func checksOut(st *ghsvc.ChecksStatus) map[string]any {
	fails := make([]map[string]any, 0, len(st.Failures))
	for _, f := range st.Failures {
		fails = append(fails, map[string]any{"name": f.Name, "conclusion": f.Conclusion, "summary_url": f.SummaryURL})
	}
	return map[string]any{"sha": st.SHA, "state": st.State, "verdict": st.Verdict, "passed": st.Passed, "empty": st.Empty, "combined": st.CombinedState, "check_count": st.CheckCount, "status_count": st.StatusCount, "failures": fails}
}
func readyOut(got *ghsvc.ReadyReport) map[string]any {
	out := map[string]any{"ready": got.Ready, "reason": got.Reason, "expected_head_sha": got.ExpectedSHA, "head_sha": got.HeadSHA}
	if got.PR != nil {
		out["pr"] = prOut(got.PR)
	}
	if got.Checks != nil {
		out["checks"] = checksOut(got.Checks)
	}
	return out
}
func str(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }
func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		if int64(int(n)) == n {
			return int(n)
		}
	case float64:
		return int(n)
	}
	return 0
}
