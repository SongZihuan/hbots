package githubflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	defaultGitHubAPI, githubAPIVersion      = "https://api.github.com", "2022-11-28"
	githubAccept, maxGitHubBody             = "application/vnd.github+json", 10 << 20
	CIPending, CISuccess, CIFailure         = "pending", "success", "failure"
	CheckPending, CheckPassed, CheckFailed  = "pending", "passed", "failed"
	ReasonSHAChanged, ReasonMergeConflict   = "sha_changed", "merge_conflict"
	ReasonChecksFailed, ReasonChecksPending = "checks_failed", "checks_pending"
	ReasonPRNotOpen, ReasonPRDraft          = "pr_not_open", "pr_draft"
	ReasonMergeabilityUnknown               = "mergeability_unknown"
)

func PollWait(reason string) bool {
	return reason == ReasonChecksPending || reason == ReasonMergeabilityUnknown
}
func PollStop(reason string) bool {
	return reason == ReasonChecksFailed || reason == ReasonPRNotOpen || reason == ReasonPRDraft || reason == ReasonMergeConflict
}

type Client struct {
	baseURL string
	http    *http.Client
}
type PR struct {
	Number                                                     int
	Owner, Name                                                string
	State, Title, HeadSHA, HeadRef, BaseRef, HTMLURL, MergeSHA string
	MergeableState                                             string
	Merged, Draft                                              bool
	ChangedFiles, Additions, Deletions                         int
	Mergeable                                                  *bool
}
type CheckRun struct{ Name, Status, Conclusion, HTMLURL, DetailsURL string }
type CommitStatus struct{ Context, State, TargetURL, Description string }
type FailedCheck struct{ Name, Conclusion, SummaryURL string }
type ChecksStatus struct {
	SHA, State, CombinedState, Verdict string
	Passed, Empty                      bool
	Checks                             []CheckRun
	Statuses                           []CommitStatus
	Failures                           []FailedCheck
	CheckCount, StatusCount            int
}
type ReadyReport struct {
	Ready                        bool
	Reason, ExpectedSHA, HeadSHA string
	PR                           *PR
	Checks                       *ChecksStatus
}
type MergeResult struct {
	Merged  bool   `json:"merged"`
	SHA     string `json:"sha"`
	Message string `json:"message"`
}
type Comment struct {
	ID      int64  `json:"id"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
}
type Release struct {
	ID              int64  `json:"id"`
	TagName         string `json:"tag_name"`
	Name            string `json:"name"`
	TargetCommitish string `json:"target_commitish"`
	HTMLURL         string `json:"html_url"`
}

var flowLocks sync.Map

func NewClient(baseURL string, hc *http.Client) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultGitHubAPI
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), http: hc}
}
func repoPath(owner, repo, suffix string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + suffix
}
func escapeRef(name string) string {
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
func decodeJSON(body []byte, dest any) error {
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("decode github response: %w", err)
	}
	return nil
}

func (c *Client) GetPR(ctx context.Context, token, owner, repo string, number int) (*PR, error) {
	body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, fmt.Sprintf("/pulls/%d", number)), token, nil)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Number         int                       `json:"number"`
		State          string                    `json:"state"`
		Title          string                    `json:"title"`
		HTMLURL        string                    `json:"html_url"`
		Merged         bool                      `json:"merged"`
		Draft          bool                      `json:"draft"`
		ChangedFiles   int                       `json:"changed_files"`
		Additions      int                       `json:"additions"`
		Deletions      int                       `json:"deletions"`
		Mergeable      *bool                     `json:"mergeable"`
		MergeableState string                    `json:"mergeable_state"`
		MergeCommitSHA string                    `json:"merge_commit_sha"`
		Head           struct{ SHA, Ref string } `json:"head"`
		Base           struct{ Ref string }      `json:"base"`
	}
	if err := decodeJSON(body, &raw); err != nil {
		return nil, err
	}
	return &PR{Number: raw.Number, Owner: owner, Name: repo, State: raw.State, Merged: raw.Merged, Draft: raw.Draft, Title: raw.Title, HeadSHA: raw.Head.SHA, HeadRef: raw.Head.Ref, BaseRef: raw.Base.Ref, HTMLURL: raw.HTMLURL, MergeSHA: raw.MergeCommitSHA, ChangedFiles: raw.ChangedFiles, Additions: raw.Additions, Deletions: raw.Deletions, Mergeable: raw.Mergeable, MergeableState: raw.MergeableState}, nil
}

func (c *Client) GetChecks(ctx context.Context, token, owner, repo, sha string) (*ChecksStatus, error) {
	if sha = strings.TrimSpace(sha); sha == "" {
		return nil, fmt.Errorf("%w: missing commit SHA", gate.ErrInvalidState)
	}
	var checks []CheckRun
	for page := 1; page <= 20; page++ {
		body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, fmt.Sprintf("/commits/%s/check-runs?per_page=100&page=%d", url.PathEscape(sha), page)), token, nil)
		if err != nil {
			return nil, err
		}
		var raw struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				Name, Status, Conclusion string
				HTMLURL                  string `json:"html_url"`
				DetailsURL               string `json:"details_url"`
			} `json:"check_runs"`
		}
		if err := decodeJSON(body, &raw); err != nil {
			return nil, err
		}
		for _, run := range raw.CheckRuns {
			checks = append(checks, CheckRun{Name: run.Name, Status: run.Status, Conclusion: run.Conclusion, HTMLURL: run.HTMLURL, DetailsURL: run.DetailsURL})
		}
		if len(raw.CheckRuns) == 0 || len(checks) >= raw.TotalCount || len(raw.CheckRuns) < 100 {
			break
		}
	}
	var statuses []CommitStatus
	combinedState, statusCount := "", 0
	for page := 1; page <= 20; page++ {
		body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, fmt.Sprintf("/commits/%s/status?per_page=100&page=%d", url.PathEscape(sha), page)), token, nil)
		if err != nil {
			return nil, err
		}
		var combined struct {
			State      string `json:"state"`
			TotalCount int    `json:"total_count"`
			Statuses   []struct {
				Context, State, Description string
				TargetURL                   string `json:"target_url"`
			} `json:"statuses"`
		}
		if err := decodeJSON(body, &combined); err != nil {
			return nil, err
		}
		combinedState, statusCount = combined.State, combined.TotalCount
		for _, item := range combined.Statuses {
			statuses = append(statuses, CommitStatus{Context: item.Context, State: item.State, TargetURL: item.TargetURL, Description: item.Description})
		}
		if len(combined.Statuses) == 0 || len(statuses) >= combined.TotalCount || len(combined.Statuses) < 100 {
			break
		}
	}
	return evaluateChecks(sha, checks, statuses, combinedState, statusCount), nil
}
func (c *Client) GetPRChecks(ctx context.Context, token, owner, repo string, number int) (*PR, *ChecksStatus, error) {
	pr, err := c.GetPR(ctx, token, owner, repo, number)
	if err != nil {
		return nil, nil, err
	}
	st, err := c.GetChecks(ctx, token, owner, repo, pr.HeadSHA)
	return pr, st, err
}

func evaluateChecks(sha string, checks []CheckRun, statuses []CommitStatus, combined string, statusCount int) *ChecksStatus {
	st := &ChecksStatus{SHA: sha, CombinedState: combined, Checks: checks, Statuses: statuses, CheckCount: len(checks), StatusCount: statusCount, Empty: len(checks) == 0 && statusCount == 0}
	failed, pending := false, st.Empty
	for _, chk := range checks {
		if strings.ToLower(chk.Status) != "completed" {
			pending = true
			continue
		}
		switch strings.ToLower(chk.Conclusion) {
		case "success", "skipped", "neutral":
		default:
			failed = true
			link := chk.HTMLURL
			if link == "" {
				link = chk.DetailsURL
			}
			st.Failures = append(st.Failures, FailedCheck{Name: chk.Name, Conclusion: chk.Conclusion, SummaryURL: link})
		}
	}
	for _, item := range statuses {
		switch strings.ToLower(item.State) {
		case "success":
		case "pending":
			pending = true
		default:
			failed = true
			st.Failures = append(st.Failures, FailedCheck{Name: item.Context, Conclusion: item.State, SummaryURL: item.TargetURL})
		}
	}
	switch strings.ToLower(combined) {
	case "failure", "error":
		failed = true
	case "pending":
		pending = pending || statusCount > 0
	}
	switch {
	case failed:
		st.State, st.Verdict = CIFailure, CheckFailed
	case pending:
		st.State, st.Verdict = CIPending, CheckPending
	default:
		st.State, st.Verdict, st.Passed = CISuccess, CheckPassed, true
	}
	return st
}

func (c *Client) VerifyReady(ctx context.Context, token, owner, repo string, number int, expectedSHA string) (*ReadyReport, error) {
	if expectedSHA = strings.TrimSpace(expectedSHA); expectedSHA == "" {
		return nil, fmt.Errorf("%w: missing expected head SHA", gate.ErrInvalidState)
	}
	pr, err := c.GetPR(ctx, token, owner, repo, number)
	if err != nil {
		return nil, err
	}
	out := &ReadyReport{ExpectedSHA: expectedSHA, HeadSHA: pr.HeadSHA, PR: pr}
	switch {
	case pr.Merged || !strings.EqualFold(pr.State, "open"):
		out.Reason = ReasonPRNotOpen
	case pr.Draft || strings.EqualFold(pr.MergeableState, "draft"):
		out.Reason = ReasonPRDraft
	case !strings.EqualFold(strings.TrimSpace(pr.HeadSHA), expectedSHA):
		out.Reason = ReasonSHAChanged
	case (pr.Mergeable != nil && !*pr.Mergeable) || strings.EqualFold(pr.MergeableState, "dirty"):
		out.Reason = ReasonMergeConflict
	case pr.Mergeable == nil || strings.EqualFold(pr.MergeableState, "unknown") || strings.TrimSpace(pr.MergeableState) == "":
		out.Reason = ReasonMergeabilityUnknown
	default:
		st, err := c.GetChecks(ctx, token, owner, repo, pr.HeadSHA)
		if err != nil {
			return nil, err
		}
		out.Checks = st
		switch st.Verdict {
		case CheckFailed:
			out.Reason = ReasonChecksFailed
		case CheckPending:
			out.Reason = ReasonChecksPending
		default:
			out.Ready = true
		}
	}
	return out, nil
}

func (c *Client) MergePR(ctx context.Context, token, owner, repo string, number int, expectedSHA, method string) (*MergeResult, error) {
	if strings.TrimSpace(expectedSHA) == "" {
		return nil, fmt.Errorf("%w: merge requires locked SHA", gate.ErrInvalidState)
	}
	if method = strings.ToLower(strings.TrimSpace(method)); method == "" {
		method = "merge"
	}
	if method != "merge" && method != "squash" && method != "rebase" {
		return nil, fmt.Errorf("%w: unsupported merge method %q", gate.ErrInvalidState, method)
	}
	pr, err := c.GetPR(ctx, token, owner, repo, number)
	if err != nil {
		return nil, err
	}
	if err := MatchSHA(pr.HeadSHA, expectedSHA); err != nil {
		return nil, err
	}
	if pr.Merged {
		sha := pr.MergeSHA
		if sha == "" {
			sha = pr.HeadSHA
		}
		return &MergeResult{Merged: true, SHA: sha, Message: "already merged"}, nil
	}
	body, err := c.do(ctx, http.MethodPut, repoPath(owner, repo, fmt.Sprintf("/pulls/%d/merge", number)), token, map[string]any{"sha": expectedSHA, "merge_method": method})
	if err != nil {
		return nil, err
	}
	var raw MergeResult
	return &raw, decodeJSON(body, &raw)
}
func (c *Client) CommentPR(ctx context.Context, token, owner, repo string, number int, body string) (*Comment, error) {
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("%w: comment body is required", gate.ErrInvalidState)
	}
	raw, err := c.do(ctx, http.MethodPost, repoPath(owner, repo, fmt.Sprintf("/issues/%d/comments", number)), token, map[string]any{"body": body})
	if err != nil {
		return nil, err
	}
	var cmt Comment
	return &cmt, decodeJSON(raw, &cmt)
}

func (c *Client) tagCommit(ctx context.Context, token, owner, repo, tag string) (string, bool, error) {
	body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, "/git/ref/tags/"+escapeRef(tag)), token, nil)
	if errors.Is(err, gate.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var ref struct {
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := decodeJSON(body, &ref); err != nil {
		return "", false, err
	}
	sha, typ := ref.Object.SHA, ref.Object.Type
	for i := 0; typ == "tag" && i < 5; i++ {
		if body, err = c.do(ctx, http.MethodGet, repoPath(owner, repo, "/git/tags/"+url.PathEscape(sha)), token, nil); err != nil {
			return "", false, err
		}
		if err := decodeJSON(body, &ref); err != nil {
			return "", false, err
		}
		sha, typ = ref.Object.SHA, ref.Object.Type
	}
	return sha, true, nil
}
func (c *Client) releaseByTag(ctx context.Context, token, owner, repo, tag string) (*Release, error) {
	body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, "/releases/tags/"+url.PathEscape(tag)), token, nil)
	if err != nil {
		return nil, err
	}
	var rel Release
	return &rel, decodeJSON(body, &rel)
}
func (c *Client) CreateRelease(ctx context.Context, token, owner, repo, tag, name, notes, expectedSHA string) (*Release, error) {
	if strings.TrimSpace(tag) == "" || !isCommitSHA(expectedSHA) {
		return nil, fmt.Errorf("%w: release requires tag_name and locked commit SHA", gate.ErrInvalidState)
	}
	if sha, ok, err := c.tagCommit(ctx, token, owner, repo, tag); err != nil {
		return nil, err
	} else if ok {
		if err := MatchSHA(sha, expectedSHA); err != nil {
			return nil, err
		}
	}
	raw, err := c.do(ctx, http.MethodPost, repoPath(owner, repo, "/releases"), token, map[string]any{"tag_name": tag, "name": name, "body": notes, "target_commitish": strings.TrimSpace(expectedSHA)})
	if err != nil {
		return nil, err
	}
	var rel Release
	return &rel, decodeJSON(raw, &rel)
}

func (c *Client) do(ctx context.Context, method, path, token string, payload any) ([]byte, error) {
	var rdr io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", githubAccept)
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", "botgate-githubflow")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github api %s %s: %w", method, strings.Split(path, "?")[0], err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxGitHubBody {
		return nil, fmt.Errorf("github api %s %s: response truncated", method, strings.Split(path, "?")[0])
	}
	if resp.StatusCode < 400 {
		return body, nil
	}
	msg := strings.TrimSpace(string(body))
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "<redacted>")
	}
	err = fmt.Errorf("github api %s %s returned %d: %s", method, strings.Split(path, "?")[0], resp.StatusCode, msg)
	if sentinel := map[int]error{401: gate.ErrUnauthorized, 403: gate.ErrForbidden, 404: gate.ErrNotFound, 409: gate.ErrInvalidState}[resp.StatusCode]; sentinel != nil {
		return nil, fmt.Errorf("%w: %v", sentinel, err)
	}
	return nil, err
}

type flowLockKey struct{}

func lockFlow(ctx context.Context, id string) (context.Context, func()) {
	if held, _ := ctx.Value(flowLockKey{}).(string); held == id {
		return ctx, func() {}
	}
	v, _ := flowLocks.LoadOrStore(id, new(sync.Mutex))
	mu := v.(*sync.Mutex)
	mu.Lock()
	return context.WithValue(ctx, flowLockKey{}, id), mu.Unlock
}

// LockFlow serializes settle/execute work for one flow_id inside this process.
func LockFlow(ctx context.Context, id string) (context.Context, func()) {
	return lockFlow(ctx, id)
}
func lockBroken(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "does not match approved SHA") || strings.Contains(err.Error(), "returned 409"))
}
func finishFlow(ctx context.Context, st *Store, id string, status ApprovalStatus, reason string) (*FlowRecord, error) {
	if ok, err := st.UpdateFlowIf(ctx, id, StatusApproved, status, reason); err != nil {
		return nil, err
	} else if !ok {
		if _, err := st.UpdateFlowIf(ctx, id, StatusSettling, status, reason); err != nil {
			return nil, err
		}
	}
	got, err := st.GetFlow(ctx, id)
	if err != nil {
		return nil, err
	}
	if got.Status == StatusExecuted || got.Status == status {
		return got, nil
	}
	return got, fmt.Errorf("%w: flow %s is %s", gate.ErrInvalidState, id, got.Status)
}

// ExecuteDirect is the legacy githubflow.execute entry. Auto-settle release
// tickets must go through settle, which re-runs VerifyReady before merge.
func ExecuteDirect(ctx context.Context, st *Store, cli *Client, token, flowID, mergeMethod string) (*FlowRecord, error) {
	rec, err := st.GetFlow(ctx, flowID)
	if err != nil {
		return nil, err
	}
	if rec.ReleaseLoop() {
		return nil, fmt.Errorf("%w: flow %s is a github.release ticket and must settle through VerifyReady", gate.ErrForbidden, flowID)
	}
	return ExecuteApproved(ctx, st, cli, token, flowID, mergeMethod)
}

func ExecuteApproved(ctx context.Context, st *Store, cli *Client, token, flowID, mergeMethod string) (*FlowRecord, error) {
	ctx, unlock := lockFlow(ctx, flowID)
	defer unlock()
	rec, err := st.GetFlow(ctx, flowID)
	if err != nil {
		return nil, err
	}
	if rec.Status == StatusExecuted {
		return rec, nil
	}
	if rec.Status != StatusApproved && rec.Status != StatusSettling {
		return nil, fmt.Errorf("%w: flow %s is %s", gate.ErrInvalidState, flowID, rec.Status)
	}
	lock := rec.Lock
	switch lock.Action {
	case ActionMerge:
		_, err = cli.MergePR(ctx, token, lock.Owner, lock.Name, lock.PRNumber, lock.HeadSHA, mergeMethod)
	case ActionRelease:
		if lock.PRNumber > 0 {
			var pr *PR
			if pr, err = cli.GetPR(ctx, token, lock.Owner, lock.Name, lock.PRNumber); err == nil {
				err = MatchSHA(pr.HeadSHA, lock.HeadSHA)
			}
		}
		if err == nil {
			if _, relErr := cli.releaseByTag(ctx, token, lock.Owner, lock.Name, lock.ReleaseTag); relErr == nil {
				sha, ok, tagErr := cli.tagCommit(ctx, token, lock.Owner, lock.Name, lock.ReleaseTag)
				if tagErr != nil {
					err = tagErr
				} else if !ok {
					err = fmt.Errorf("%w: release exists without tag ref", gate.ErrInvalidState)
				} else {
					err = MatchSHA(sha, lock.HeadSHA)
				}
			} else if !errors.Is(relErr, gate.ErrNotFound) {
				err = relErr
			} else {
				_, err = cli.CreateRelease(ctx, token, lock.Owner, lock.Name, lock.ReleaseTag, lock.ReleaseTag, "", lock.HeadSHA)
			}
		}
	default:
		err = fmt.Errorf("%w: unsupported action %q", gate.ErrInvalidState, lock.Action)
	}
	if err != nil {
		if lockBroken(err) {
			if got, failErr := finishFlow(ctx, st, rec.ID, StatusFailed, err.Error()); failErr == nil && got.Status == StatusExecuted {
				return got, nil
			}
		}
		return nil, err
	}
	return finishFlow(ctx, st, rec.ID, StatusExecuted, "executed")
}
