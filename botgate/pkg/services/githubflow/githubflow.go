package githubflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

const (
	defaultBaseURL   = "https://api.github.com"
	githubAPIVersion = "2022-11-28"
	githubAccept     = "application/vnd.github+json"
	maxResponseBytes = 1 << 20
	userAgent        = "botgate-githubflow"
	CIPending        = "pending"
	CISuccess        = "success"
	CIFailure        = "failure"
)

// Client is a standalone GitHub REST client for PR status, CI, merge, and release.
// It has zero BotGate plugin/Starlark coupling; callers inject a plaintext token
// only at the HTTP I/O boundary.
type Client struct {
	baseURL string
	http    *http.Client
}

// PR is the minimal pull-request snapshot needed by GitHubFlow.
type PR struct {
	Owner   string `json:"owner"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	State   string `json:"state"`
	Merged  bool   `json:"merged"`
	Title   string `json:"title"`
	HeadSHA string `json:"head_sha"`
	HeadRef string `json:"head_ref"`
	BaseRef string `json:"base_ref"`
	HTMLURL string `json:"html_url"`
}

// CheckRun is one GitHub Checks API run on a commit.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// CombinedStatus is the legacy combined commit-status view.
type CombinedStatus struct {
	State      string `json:"state"`
	SHA        string `json:"sha"`
	TotalCount int    `json:"total_count"`
}

// CIVerdict is the evaluated CI outcome for a commit.
type CIVerdict struct {
	SHA         string         `json:"sha"`
	State       string         `json:"state"`
	Passed      bool           `json:"passed"`
	Checks      []CheckRun     `json:"checks"`
	Combined    CombinedStatus `json:"combined"`
	CheckCount  int            `json:"check_count"`
	StatusCount int            `json:"status_count"`
}

// PollState stores ETags and last successful bodies for conditional polling.
type PollState struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	etag string
	body []byte
}

// PollResult is one conditional poll of PR + CI.
type PollResult struct {
	NotModified bool      `json:"not_modified"`
	PR          PR        `json:"pr"`
	CI          CIVerdict `json:"ci"`
}

// MergeResult is the GitHub merge API outcome.
type MergeResult struct {
	Merged  bool   `json:"merged"`
	SHA     string `json:"sha"`
	Message string `json:"message"`
}

// ReleaseRequest is the minimal create-release payload with SHA lock.
type ReleaseRequest struct {
	TagName         string
	Name            string
	Body            string
	TargetCommitish string
	ExpectedSHA     string
	PRNumber        int
	Draft           bool
	Prerelease      bool
}

// Release is the created GitHub release snapshot.
type Release struct {
	ID              int64  `json:"id"`
	TagName         string `json:"tag_name"`
	Name            string `json:"name"`
	TargetCommitish string `json:"target_commitish"`
	HTMLURL         string `json:"html_url"`
}

// ApprovalLock is the gateway-generated structured approval payload.
// Work tickets should display these fields rather than a Bot-authored summary.
type ApprovalLock struct {
	Action      string            `json:"action"`
	Repo        string            `json:"repo"`
	Owner       string            `json:"owner"`
	Name        string            `json:"name"`
	PRNumber    int               `json:"pr_number"`
	HeadSHA     string            `json:"head_sha"`
	Environment string            `json:"environment"`
	Fields      map[string]string `json:"fields"`
}

// New creates a GitHubFlow client targeting baseURL (default https://api.github.com).
func New(baseURL string, hc *http.Client) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultBaseURL
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    hc,
	}
}

// NewPollState creates an empty conditional-poll cache.
func NewPollState() *PollState {
	return &PollState{entries: make(map[string]cacheEntry)}
}

// GetPR fetches a pull request, including the current head SHA.
func (c *Client) GetPR(ctx context.Context, token, owner, repo string, number int) (*PR, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	_, body, _, err := c.do(ctx, http.MethodGet, path, token, "", nil, false)
	if err != nil {
		return nil, err
	}
	pr, err := decodePR(owner, repo, body)
	if err != nil {
		return nil, err
	}
	return pr, nil
}

// GetCI fetches Checks and combined commit status for sha and evaluates them.
func (c *Client) GetCI(ctx context.Context, token, owner, repo, sha string) (*CIVerdict, error) {
	checks, _, err := c.fetchCheckRuns(ctx, token, owner, repo, sha, nil)
	if err != nil {
		return nil, err
	}
	statusPath := fmt.Sprintf("/repos/%s/%s/commits/%s/status?per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	_, statusBody, _, err := c.do(ctx, http.MethodGet, statusPath, token, "", nil, false)
	if err != nil {
		return nil, err
	}
	combined, err := decodeCombinedStatus(statusBody)
	if err != nil {
		return nil, err
	}
	v := EvaluateCI(checks, combined)
	v.SHA = sha
	return &v, nil
}

// Poll performs conditional GETs for the PR and its head CI. When every endpoint
// returns 304 Not Modified, NotModified is true and the previous snapshot is reused.
func (c *Client) Poll(ctx context.Context, token, owner, repo string, number int, state *PollState) (*PollResult, error) {
	if state == nil {
		state = NewPollState()
	}
	prPath := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	prStatus, prBody, _, err := c.doCached(ctx, http.MethodGet, prPath, token, state)
	if err != nil {
		return nil, err
	}
	pr, err := decodePR(owner, repo, prBody)
	if err != nil {
		return nil, err
	}

	checks, checksUnchanged, err := c.fetchCheckRuns(ctx, token, owner, repo, pr.HeadSHA, state)
	if err != nil {
		return nil, err
	}

	statusPath := fmt.Sprintf("/repos/%s/%s/commits/%s/status?per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(pr.HeadSHA))
	combStatus, combBody, _, err := c.doCached(ctx, http.MethodGet, statusPath, token, state)
	if err != nil {
		return nil, err
	}
	combined, err := decodeCombinedStatus(combBody)
	if err != nil {
		return nil, err
	}

	verdict := EvaluateCI(checks, combined)
	verdict.SHA = pr.HeadSHA
	return &PollResult{
		NotModified: prStatus == http.StatusNotModified && checksUnchanged && combStatus == http.StatusNotModified,
		PR:          *pr,
		CI:          verdict,
	}, nil
}

// MergePR merges a pull request only when the current head SHA matches expectedSHA.
func (c *Client) MergePR(ctx context.Context, token, owner, repo string, number int, expectedSHA, method string) (*MergeResult, error) {
	if strings.TrimSpace(expectedSHA) == "" {
		return nil, fmt.Errorf("%w: merge requires locked expected_sha", gate.ErrInvalidState)
	}
	pr, err := c.GetPR(ctx, token, owner, repo, number)
	if err != nil {
		return nil, err
	}
	if err := MatchSHA(pr.HeadSHA, expectedSHA); err != nil {
		return nil, err
	}
	if method == "" {
		method = "merge"
	}
	payload := map[string]any{
		"sha":          expectedSHA,
		"merge_method": method,
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", url.PathEscape(owner), url.PathEscape(repo), number)
	_, body, _, err := c.do(ctx, http.MethodPut, path, token, "", payload, false)
	if err != nil {
		return nil, err
	}
	var raw struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode merge response: %w", err)
	}
	return &MergeResult{Merged: raw.Merged, SHA: raw.SHA, Message: raw.Message}, nil
}

// CreateRelease creates a GitHub release after verifying ExpectedSHA against the
// target commit and, when PRNumber is set, the pull request head SHA.
func (c *Client) CreateRelease(ctx context.Context, token, owner, repo string, req ReleaseRequest) (*Release, error) {
	if strings.TrimSpace(req.TagName) == "" {
		return nil, fmt.Errorf("release requires tag_name")
	}
	if strings.TrimSpace(req.ExpectedSHA) == "" {
		return nil, fmt.Errorf("%w: release requires locked expected_sha", gate.ErrInvalidState)
	}
	target := req.TargetCommitish
	if target == "" {
		target = req.ExpectedSHA
	}
	if err := MatchSHA(target, req.ExpectedSHA); err != nil {
		return nil, err
	}
	if req.PRNumber > 0 {
		pr, err := c.GetPR(ctx, token, owner, repo, req.PRNumber)
		if err != nil {
			return nil, err
		}
		if err := MatchSHA(pr.HeadSHA, req.ExpectedSHA); err != nil {
			return nil, err
		}
	}
	payload := map[string]any{
		"tag_name":         req.TagName,
		"target_commitish": req.ExpectedSHA,
		"draft":            req.Draft,
		"prerelease":       req.Prerelease,
	}
	if req.Name != "" {
		payload["name"] = req.Name
	}
	if req.Body != "" {
		payload["body"] = req.Body
	}
	path := fmt.Sprintf("/repos/%s/%s/releases", url.PathEscape(owner), url.PathEscape(repo))
	_, body, _, err := c.do(ctx, http.MethodPost, path, token, "", payload, false)
	if err != nil {
		return nil, err
	}
	var rel Release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("decode release response: %w", err)
	}
	return &rel, nil
}

// BuildApprovalLock snapshots the current PR head SHA into structured approval fields.
func (c *Client) BuildApprovalLock(ctx context.Context, token, owner, repo string, number int, action, environment string) (*ApprovalLock, error) {
	pr, err := c.GetPR(ctx, token, owner, repo, number)
	if err != nil {
		return nil, err
	}
	if action == "" {
		action = "merge"
	}
	lock := &ApprovalLock{
		Action:      action,
		Repo:        owner + "/" + repo,
		Owner:       owner,
		Name:        repo,
		PRNumber:    number,
		HeadSHA:     pr.HeadSHA,
		Environment: environment,
		Fields: map[string]string{
			"action":      action,
			"repo":        owner + "/" + repo,
			"pr_number":   fmt.Sprintf("%d", number),
			"head_sha":    pr.HeadSHA,
			"environment": environment,
		},
	}
	return lock, nil
}

// MatchSHA rejects execution when the live SHA differs from the approval lock.
func MatchSHA(current, expected string) error {
	cur := strings.TrimSpace(current)
	exp := strings.TrimSpace(expected)
	if exp == "" {
		return fmt.Errorf("%w: missing locked SHA", gate.ErrInvalidState)
	}
	if !strings.EqualFold(cur, exp) {
		return fmt.Errorf("%w: PR head SHA %s does not match approved SHA %s", gate.ErrInvalidState, cur, exp)
	}
	return nil
}

// EvaluateCI combines Checks API runs and the combined commit status into one verdict.
func EvaluateCI(checks []CheckRun, combined CombinedStatus) CIVerdict {
	v := CIVerdict{
		Checks:      checks,
		Combined:    combined,
		CheckCount:  len(checks),
		StatusCount: combined.TotalCount,
	}
	failed := false
	pending := false

	for _, chk := range checks {
		status := strings.ToLower(chk.Status)
		conclusion := strings.ToLower(chk.Conclusion)
		if status != "completed" {
			pending = true
			continue
		}
		switch conclusion {
		case "success", "skipped", "neutral":
		default:
			failed = true
		}
	}

	switch strings.ToLower(combined.State) {
	case "failure", "error":
		failed = true
	case "pending":
		if combined.TotalCount > 0 {
			pending = true
		}
	case "success":
	case "":
	default:
		if combined.TotalCount > 0 {
			pending = true
		}
	}

	if len(checks) == 0 && combined.TotalCount == 0 {
		pending = true
	}

	switch {
	case failed:
		v.State = CIFailure
	case pending:
		v.State = CIPending
	default:
		v.State = CISuccess
		v.Passed = true
	}
	return v
}

func (c *Client) doCached(ctx context.Context, method, path, token string, state *PollState) (int, []byte, string, error) {
	etag := ""
	if state != nil {
		state.mu.Lock()
		if ent, ok := state.entries[path]; ok {
			etag = ent.etag
		}
		state.mu.Unlock()
	}
	status, body, newETag, err := c.do(ctx, method, path, token, etag, nil, true)
	if err != nil {
		return 0, nil, "", err
	}
	if status == http.StatusNotModified {
		if state == nil {
			return 0, nil, "", fmt.Errorf("github api returned 304 without poll state")
		}
		state.mu.Lock()
		ent, ok := state.entries[path]
		state.mu.Unlock()
		if !ok || len(ent.body) == 0 {
			return 0, nil, "", fmt.Errorf("github api returned 304 without cached body")
		}
		return status, ent.body, ent.etag, nil
	}
	if state != nil {
		state.mu.Lock()
		state.entries[path] = cacheEntry{etag: newETag, body: append([]byte(nil), body...)}
		state.mu.Unlock()
	}
	return status, body, newETag, nil
}

func (c *Client) do(ctx context.Context, method, path, token, etag string, payload any, allow304 bool) (int, []byte, string, error) {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, "", err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Accept", githubAccept)
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", userAgent)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, "", fmt.Errorf("github api %s %s: %w", method, redactPath(path), err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, "", err
	}
	newETag := resp.Header.Get("ETag")
	if resp.StatusCode == http.StatusNotModified && allow304 {
		return resp.StatusCode, nil, firstNonEmpty(newETag, etag), nil
	}
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(respBody))
		msg = redactSecret(msg, token)
		return resp.StatusCode, respBody, newETag, fmt.Errorf("github api %s %s returned %d: %s", method, redactPath(path), resp.StatusCode, msg)
	}
	return resp.StatusCode, respBody, newETag, nil
}

func decodePR(owner, repo string, body []byte) (*PR, error) {
	var raw struct {
		Number  int    `json:"number"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode pull request: %w", err)
	}
	return &PR{
		Owner:   owner,
		Repo:    repo,
		Number:  raw.Number,
		State:   raw.State,
		Merged:  raw.Merged,
		Title:   raw.Title,
		HeadSHA: raw.Head.SHA,
		HeadRef: raw.Head.Ref,
		BaseRef: raw.Base.Ref,
		HTMLURL: raw.HTMLURL,
	}, nil
}

func decodeCheckRuns(body []byte) ([]CheckRun, int, error) {
	var raw struct {
		TotalCount int        `json:"total_count"`
		CheckRuns  []CheckRun `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, 0, fmt.Errorf("decode check runs: %w", err)
	}
	if raw.CheckRuns == nil {
		raw.CheckRuns = []CheckRun{}
	}
	return raw.CheckRuns, raw.TotalCount, nil
}

func (c *Client) fetchCheckRuns(ctx context.Context, token, owner, repo, sha string, state *PollState) ([]CheckRun, bool, error) {
	var all []CheckRun
	all304 := true
	total := 0
	for page := 1; page <= 20; page++ {
		path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?per_page=100&page=%d", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha), page)
		var (
			status int
			body   []byte
			err    error
		)
		if state != nil {
			status, body, _, err = c.doCached(ctx, http.MethodGet, path, token, state)
		} else {
			status, body, _, err = c.do(ctx, http.MethodGet, path, token, "", nil, false)
		}
		if err != nil {
			return nil, false, err
		}
		if status != http.StatusNotModified {
			all304 = false
		}
		runs, pageTotal, err := decodeCheckRuns(body)
		if err != nil {
			return nil, false, err
		}
		if pageTotal > total {
			total = pageTotal
		}
		all = append(all, runs...)
		if len(runs) == 0 || (total > 0 && len(all) >= total) || len(runs) < 100 {
			break
		}
	}
	if total > 0 && len(all) < total {
		return nil, false, fmt.Errorf("github check-runs truncated: got %d of %d", len(all), total)
	}
	if all == nil {
		all = []CheckRun{}
	}
	return all, all304 && state != nil, nil
}

func decodeCombinedStatus(body []byte) (CombinedStatus, error) {
	var raw CombinedStatus
	if err := json.Unmarshal(body, &raw); err != nil {
		return CombinedStatus{}, fmt.Errorf("decode combined status: %w", err)
	}
	return raw, nil
}

func redactSecret(s, token string) string {
	if token == "" || s == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<redacted>")
}

func redactPath(path string) string {
	if i := strings.Index(path, "?"); i >= 0 {
		return path[:i]
	}
	return path
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
