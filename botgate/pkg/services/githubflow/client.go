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
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

const (
	defaultGitHubAPI, githubAPIVersion = "https://api.github.com", "2022-11-28"
	githubAccept, maxGitHubBody        = "application/vnd.github+json", 1 << 20
	CIPending, CISuccess, CIFailure    = "pending", "success", "failure"
)

type Client struct {
	baseURL string
	http    *http.Client
}

type PR struct {
	Number                                           int
	State, Title, HeadSHA, HeadRef, BaseRef, HTMLURL string
	Merged                                           bool
}
type CheckRun struct{ Name, Status, Conclusion string }
type ChecksStatus struct {
	SHA, State, CombinedState string
	Passed                    bool
	Checks                    []CheckRun
	CheckCount, StatusCount   int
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

func (c *Client) GetPR(ctx context.Context, token, owner, repo string, number int) (*PR, error) {
	body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, fmt.Sprintf("/pulls/%d", number)), token, nil)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Number  int                       `json:"number"`
		State   string                    `json:"state"`
		Title   string                    `json:"title"`
		HTMLURL string                    `json:"html_url"`
		Merged  bool                      `json:"merged"`
		Head    struct{ SHA, Ref string } `json:"head"`
		Base    struct{ Ref string }      `json:"base"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode pull request: %w", err)
	}
	return &PR{Number: raw.Number, State: raw.State, Merged: raw.Merged, Title: raw.Title, HeadSHA: raw.Head.SHA, HeadRef: raw.Head.Ref, BaseRef: raw.Base.Ref, HTMLURL: raw.HTMLURL}, nil
}

func (c *Client) GetChecks(ctx context.Context, token, owner, repo, sha string) (*ChecksStatus, error) {
	if sha = strings.TrimSpace(sha); sha == "" {
		return nil, fmt.Errorf("%w: missing commit SHA", gate.ErrInvalidState)
	}
	body, err := c.do(ctx, http.MethodGet, repoPath(owner, repo, "/commits/"+url.PathEscape(sha)+"/check-runs?per_page=100"), token, nil)
	if err != nil {
		return nil, err
	}
	var raw struct {
		TotalCount int                                         `json:"total_count"`
		CheckRuns  []struct{ Name, Status, Conclusion string } `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode check runs: %w", err)
	}
	checks := make([]CheckRun, 0, len(raw.CheckRuns))
	for _, run := range raw.CheckRuns {
		checks = append(checks, CheckRun{Name: run.Name, Status: run.Status, Conclusion: run.Conclusion})
	}
	body, err = c.do(ctx, http.MethodGet, repoPath(owner, repo, "/commits/"+url.PathEscape(sha)+"/status?per_page=100"), token, nil)
	if err != nil {
		return nil, err
	}
	var combined struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
	}
	if err := json.Unmarshal(body, &combined); err != nil {
		return nil, fmt.Errorf("decode combined status: %w", err)
	}
	return evaluateChecks(sha, checks, combined.State, combined.TotalCount), nil
}

func (c *Client) GetPRChecks(ctx context.Context, token, owner, repo string, number int) (*PR, *ChecksStatus, error) {
	pr, err := c.GetPR(ctx, token, owner, repo, number)
	if err != nil {
		return nil, nil, err
	}
	st, err := c.GetChecks(ctx, token, owner, repo, pr.HeadSHA)
	return pr, st, err
}

func evaluateChecks(sha string, checks []CheckRun, combined string, statusCount int) *ChecksStatus {
	st := &ChecksStatus{SHA: sha, CombinedState: combined, Checks: checks, CheckCount: len(checks), StatusCount: statusCount}
	failed, pending := false, len(checks) == 0 && statusCount == 0
	for _, chk := range checks {
		if strings.ToLower(chk.Status) != "completed" {
			pending = true
			continue
		}
		switch strings.ToLower(chk.Conclusion) {
		case "success", "skipped", "neutral":
		default:
			failed = true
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
		st.State = CIFailure
	case pending:
		st.State = CIPending
	default:
		st.State, st.Passed = CISuccess, true
	}
	return st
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
	body, err := c.do(ctx, http.MethodPut, repoPath(owner, repo, fmt.Sprintf("/pulls/%d/merge", number)), token, map[string]any{"sha": expectedSHA, "merge_method": method})
	if err != nil {
		return nil, err
	}
	var raw MergeResult
	return &raw, json.Unmarshal(body, &raw)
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
	return &cmt, json.Unmarshal(raw, &cmt)
}

func (c *Client) CreateRelease(ctx context.Context, token, owner, repo, tag, name, notes, expectedSHA string) (*Release, error) {
	if strings.TrimSpace(tag) == "" || !isCommitSHA(expectedSHA) {
		return nil, fmt.Errorf("%w: release requires tag_name and locked commit SHA", gate.ErrInvalidState)
	}
	raw, err := c.do(ctx, http.MethodPost, repoPath(owner, repo, "/releases"), token, map[string]any{"tag_name": tag, "name": name, "body": notes, "target_commitish": strings.TrimSpace(expectedSHA)})
	if err != nil {
		return nil, err
	}
	var rel Release
	return &rel, json.Unmarshal(raw, &rel)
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 400 {
		return body, nil
	}
	msg := strings.TrimSpace(string(body))
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "<redacted>")
	}
	err = fmt.Errorf("github api %s %s returned %d: %s", method, strings.Split(path, "?")[0], resp.StatusCode, msg)
	if sentinel := map[int]error{401: gate.ErrUnauthorized, 403: gate.ErrForbidden, 404: gate.ErrNotFound, 405: gate.ErrInvalidState, 409: gate.ErrInvalidState}[resp.StatusCode]; sentinel != nil {
		return nil, fmt.Errorf("%w: %v", sentinel, err)
	}
	return nil, err
}

func ExecuteApproved(ctx context.Context, st *Store, cli *Client, token, flowID, mergeMethod string) (*FlowRecord, error) {
	rec, err := st.GetFlow(ctx, flowID)
	if err != nil {
		return nil, err
	}
	if rec.Status == StatusExecuted {
		return rec, nil
	}
	if rec.Status != StatusApproved {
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
			_, err = cli.CreateRelease(ctx, token, lock.Owner, lock.Name, lock.ReleaseTag, lock.ReleaseTag, "", lock.HeadSHA)
		}
	default:
		err = fmt.Errorf("%w: unsupported action %q", gate.ErrInvalidState, lock.Action)
	}
	if err != nil {
		if errors.Is(err, gate.ErrInvalidState) {
			_ = st.UpdateFlowStatus(ctx, rec.ID, StatusFailed, err.Error())
		}
		return nil, err
	}
	if err := st.UpdateFlowStatus(ctx, rec.ID, StatusExecuted, "executed"); err != nil {
		return nil, err
	}
	return st.GetFlow(ctx, rec.ID)
}
