package githubflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
)

const testToken = "ghp_unit_test_token_do_not_leak"
const testSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const otherSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type mockGitHub struct {
	prSHA           atomic.Value
	checkStatus     string
	checkConclusion string
	combinedState   string
	combinedCount   int
	mergeHits       atomic.Int32
	releaseHits     atomic.Int32
	commentHits     atomic.Int32
	lastMergeMethod atomic.Value
	lastMergeSHA    atomic.Value
	lastReleaseSHA  atomic.Value
	lastComment     atomic.Value
	lastAuth        atomic.Value
	failMerge       atomic.Bool
}

func (m *mockGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		m.lastAuth.Store(r.Header.Get("Authorization"))
		sha, _ := m.prSHA.Load().(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 12, "state": "open", "merged": false, "title": "ship it",
			"html_url": "https://github.com/acme/app/pull/12",
			"head":     map[string]any{"sha": sha, "ref": "feat"},
			"base":     map[string]any{"ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"check_runs": []map[string]any{{
				"name": "ci", "status": m.checkStatus, "conclusion": m.checkConclusion,
			}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": m.combinedState, "sha": r.PathValue("sha"), "total_count": m.combinedCount,
		})
	})
	mux.HandleFunc("PUT /repos/{owner}/{repo}/pulls/{number}/merge", func(w http.ResponseWriter, r *http.Request) {
		m.mergeHits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		m.lastMergeSHA.Store(body["sha"])
		m.lastMergeMethod.Store(body["merge_method"])
		if m.failMerge.Load() {
			http.Error(w, "merge failed for "+testToken, http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": "mergedsha", "merged": true, "message": "ok"})
	})
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		m.commentHits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		m.lastComment.Store(body["body"])
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "body": body["body"], "html_url": "https://github.com/acme/app/pull/12#issuecomment-9"})
	})
	mux.HandleFunc("POST /repos/{owner}/{repo}/releases", func(w http.ResponseWriter, r *http.Request) {
		m.releaseHits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		m.lastReleaseSHA.Store(body["target_commitish"])
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 3, "tag_name": body["tag_name"], "name": body["name"],
			"target_commitish": body["target_commitish"], "html_url": "https://github.com/acme/app/releases/tag/v1",
		})
	})
	return mux
}

func startGitHub(t *testing.T, mock *mockGitHub) *githubflow.Client {
	t.Helper()
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	return githubflow.NewClient(srv.URL, srv.Client())
}

func TestGetPRAndChecksStatus(t *testing.T) {
	mock := &mockGitHub{checkStatus: "completed", checkConclusion: "success", combinedState: "success", combinedCount: 1}
	mock.prSHA.Store(testSHA)
	cli := startGitHub(t, mock)
	ctx := context.Background()

	pr, err := cli.GetPR(ctx, testToken, "acme", "app", 12)
	if err != nil {
		t.Fatalf("GetPR: %v", err)
	}
	if pr.HeadSHA != testSHA || pr.Number != 12 || pr.BaseRef != "main" {
		t.Fatalf("unexpected PR: %+v", pr)
	}
	if got, _ := mock.lastAuth.Load().(string); got != "Bearer "+testToken {
		t.Fatalf("missing bearer token, got %q", got)
	}

	st, err := cli.GetChecks(ctx, testToken, "acme", "app", pr.HeadSHA)
	if err != nil {
		t.Fatalf("GetChecks: %v", err)
	}
	if !st.Passed || st.State != githubflow.CISuccess || st.SHA != testSHA {
		t.Fatalf("expected passing checks, got %+v", st)
	}

	pr2, checks, err := cli.GetPRChecks(ctx, testToken, "acme", "app", 12)
	if err != nil || pr2.HeadSHA != testSHA || !checks.Passed {
		t.Fatalf("GetPRChecks: pr=%+v checks=%+v err=%v", pr2, checks, err)
	}
}

func TestGetChecksPendingAndFailure(t *testing.T) {
	mock := &mockGitHub{checkStatus: "in_progress", combinedState: "pending", combinedCount: 1}
	mock.prSHA.Store(testSHA)
	cli := startGitHub(t, mock)
	pending, err := cli.GetChecks(context.Background(), testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("pending GetChecks: %v", err)
	}
	if pending.Passed || pending.State != githubflow.CIPending {
		t.Fatalf("expected pending, got %+v", pending)
	}

	mock.checkStatus, mock.checkConclusion, mock.combinedState = "completed", "failure", "failure"
	failed, err := cli.GetChecks(context.Background(), testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("failed GetChecks: %v", err)
	}
	if failed.Passed || failed.State != githubflow.CIFailure {
		t.Fatalf("expected failure, got %+v", failed)
	}
}

func TestMergePRLocksSHAAndSupportsMethods(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	cli := startGitHub(t, mock)
	ctx := context.Background()

	for _, method := range []string{"merge", "squash", "rebase"} {
		res, err := cli.MergePR(ctx, testToken, "acme", "app", 12, testSHA, method)
		if err != nil {
			t.Fatalf("MergePR %s: %v", method, err)
		}
		if !res.Merged || mock.lastMergeMethod.Load() != method || mock.lastMergeSHA.Load() != testSHA {
			t.Fatalf("merge %s: result=%+v method=%v sha=%v", method, res, mock.lastMergeMethod.Load(), mock.lastMergeSHA.Load())
		}
	}

	if _, err := cli.MergePR(ctx, testToken, "acme", "app", 12, otherSHA, "squash"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected SHA lock rejection, got %v", err)
	}
	if mock.mergeHits.Load() != 3 {
		t.Fatalf("SHA mismatch must not call merge API, hits=%d", mock.mergeHits.Load())
	}
	if _, err := cli.MergePR(ctx, testToken, "acme", "app", 12, testSHA, "fast-forward"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected invalid merge method, got %v", err)
	}
}

func TestCommentPRAndCreateRelease(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	cli := startGitHub(t, mock)
	ctx := context.Background()

	cmt, err := cli.CommentPR(ctx, testToken, "acme", "app", 12, "approved")
	if err != nil {
		t.Fatalf("CommentPR: %v", err)
	}
	if cmt.ID != 9 || mock.lastComment.Load() != "approved" {
		t.Fatalf("unexpected comment: %+v body=%v", cmt, mock.lastComment.Load())
	}

	rel, err := cli.CreateRelease(ctx, testToken, "acme", "app", "v1.0.0", "v1.0.0", "notes", testSHA)
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	if rel.TagName != "v1.0.0" || mock.lastReleaseSHA.Load() != testSHA {
		t.Fatalf("unexpected release: %+v sha=%v", rel, mock.lastReleaseSHA.Load())
	}
	if _, err := cli.CreateRelease(ctx, testToken, "acme", "app", "", "", "", testSHA); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected missing tag rejection, got %v", err)
	}
	if _, err := cli.CreateRelease(ctx, testToken, "acme", "app", "v1.0.0", "", "", ""); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected missing SHA rejection, got %v", err)
	}
}

func TestClientRedactsTokenOnAPIError(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	mock.failMerge.Store(true)
	cli := startGitHub(t, mock)
	_, err := cli.MergePR(context.Background(), testToken, "acme", "app", 12, testSHA, "merge")
	if err == nil {
		t.Fatal("expected merge API error")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("token leaked in error: %v", err)
	}
}

func seedApprovedFlow(t *testing.T, st *githubflow.Store, id, action, sha, tag string) {
	t.Helper()
	_, err := st.PutFlow(context.Background(), &githubflow.FlowRecord{
		ID: id,
		Lock: githubflow.ApprovalLock{
			Action: action, Owner: "acme", Name: "app", PRNumber: 12,
			HeadSHA: sha, Environment: "prod", ReleaseTag: tag,
		},
		Status: githubflow.StatusApproved,
	})
	if err != nil {
		t.Fatalf("PutFlow: %v", err)
	}
}

func TestExecuteApprovedMergeOnceAndRejectSHAChange(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	cli := startGitHub(t, mock)
	st := openTestStore(t, ":memory:")
	ctx := context.Background()
	seedApprovedFlow(t, st, "flow-merge", githubflow.ActionMerge, testSHA, "")

	got, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "flow-merge", "squash")
	if err != nil {
		t.Fatalf("ExecuteApproved: %v", err)
	}
	if got.Status != githubflow.StatusExecuted || mock.mergeHits.Load() != 1 || mock.lastMergeMethod.Load() != "squash" {
		t.Fatalf("first execute: flow=%+v hits=%d method=%v", got, mock.mergeHits.Load(), mock.lastMergeMethod.Load())
	}

	again, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "flow-merge", "squash")
	if err != nil {
		t.Fatalf("idempotent ExecuteApproved: %v", err)
	}
	if again.Status != githubflow.StatusExecuted || mock.mergeHits.Load() != 1 {
		t.Fatalf("second execute must not merge again: flow=%+v hits=%d", again, mock.mergeHits.Load())
	}

	_, err = st.PutFlow(ctx, &githubflow.FlowRecord{
		ID: "flow-stale",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionMerge, Owner: "acme", Name: "app",
			PRNumber: 13, HeadSHA: testSHA, Environment: "prod",
		},
		Status: githubflow.StatusApproved,
	})
	if err != nil {
		t.Fatalf("PutFlow stale: %v", err)
	}
	mock.prSHA.Store(otherSHA)
	if _, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "flow-stale", "merge"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("expected SHA change rejection, got %v", err)
	}
	if mock.mergeHits.Load() != 1 {
		t.Fatalf("SHA change must not merge, hits=%d", mock.mergeHits.Load())
	}
	stale, err := st.GetFlow(ctx, "flow-stale")
	if err != nil || stale.Status != githubflow.StatusFailed {
		t.Fatalf("stale flow should be failed: %+v err=%v", stale, err)
	}
}

func TestExecuteApprovedReleaseAndGuards(t *testing.T) {
	mock := &mockGitHub{}
	mock.prSHA.Store(testSHA)
	cli := startGitHub(t, mock)
	st := openTestStore(t, ":memory:")
	ctx := context.Background()
	seedApprovedFlow(t, st, "flow-rel", githubflow.ActionRelease, testSHA, "v1.0.0")

	got, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "flow-rel", "")
	if err != nil {
		t.Fatalf("release ExecuteApproved: %v", err)
	}
	if got.Status != githubflow.StatusExecuted || mock.releaseHits.Load() != 1 || mock.lastReleaseSHA.Load() != testSHA {
		t.Fatalf("release execute: flow=%+v hits=%d sha=%v", got, mock.releaseHits.Load(), mock.lastReleaseSHA.Load())
	}
	if _, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "flow-rel", ""); err != nil || mock.releaseHits.Load() != 1 {
		t.Fatalf("release must be idempotent: err=%v hits=%d", err, mock.releaseHits.Load())
	}

	_, err = st.PutFlow(ctx, &githubflow.FlowRecord{
		ID: "flow-pending",
		Lock: githubflow.ApprovalLock{
			Action: githubflow.ActionMerge, Owner: "acme", Name: "app", PRNumber: 12, HeadSHA: testSHA,
		},
	})
	if err != nil {
		t.Fatalf("PutFlow pending: %v", err)
	}
	if _, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "flow-pending", "merge"); !errors.Is(err, gate.ErrInvalidState) {
		t.Fatalf("pending flow must not execute, got %v", err)
	}
	if _, err := githubflow.ExecuteApproved(ctx, st, cli, testToken, "missing", "merge"); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("missing flow: %v", err)
	}
}
