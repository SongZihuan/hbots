package githubflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
)

type readyMock struct {
	sha, state, mergeState, checkStatus, checkConclusion, checkName, checkURL string
	combined, statusName, statusState, statusURL                              string
	draft, merged                                                             bool
	mergeable                                                                 *bool
	changed, additions, deletions, statusCount, checkCount                    int
	emptyChecks                                                               bool
}

func boolPtr(v bool) *bool { return &v }

func (m *readyMock) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		state := m.state
		if state == "" {
			state = "open"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 12, "state": state, "draft": m.draft, "merged": m.merged, "title": "ship it",
			"html_url": "https://github.com/acme/app/pull/12", "changed_files": m.changed,
			"additions": m.additions, "deletions": m.deletions, "mergeable": m.mergeable,
			"mergeable_state": m.mergeState,
			"head":            map[string]any{"sha": m.sha, "ref": "feat"},
			"base":            map[string]any{"ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, _ *http.Request) {
		if m.emptyChecks {
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []any{}})
			return
		}
		name, status, conclusion, url := m.checkName, m.checkStatus, m.checkConclusion, m.checkURL
		if name == "" {
			name = "ci"
		}
		if status == "" {
			status = "completed"
		}
		if conclusion == "" {
			conclusion = "success"
		}
		count := m.checkCount
		if count == 0 {
			count = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": count,
			"check_runs": []map[string]any{{
				"name": name, "status": status, "conclusion": conclusion, "html_url": url, "details_url": url,
			}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		combined, count := m.combined, m.statusCount
		if combined == "" {
			combined = "success"
		}
		statuses := []map[string]any{}
		if m.statusName != "" {
			st := m.statusState
			if st == "" {
				st = "success"
			}
			statuses = append(statuses, map[string]any{
				"context": m.statusName, "state": st, "target_url": m.statusURL,
			})
			if count == 0 {
				count = 1
			}
		} else if count == 0 && combined == "success" {
			count = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": combined, "sha": r.PathValue("sha"), "total_count": count, "statuses": statuses,
		})
	})
	return mux
}

func startReadyGitHub(t *testing.T, mock *readyMock) *githubflow.Client {
	t.Helper()
	if mock.sha == "" {
		mock.sha = testSHA
	}
	if mock.mergeable == nil && mock.mergeState == "" {
		mock.mergeable, mock.mergeState = boolPtr(true), "clean"
	}
	if mock.changed == 0 && mock.additions == 0 && mock.deletions == 0 {
		mock.changed, mock.additions, mock.deletions = 3, 10, 2
	}
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	return githubflow.NewClient(srv.URL, srv.Client())
}

func TestGetPRSnapshotIncludesAntiSpoofFields(t *testing.T) {
	cli := startReadyGitHub(t, &readyMock{draft: true, mergeable: boolPtr(false), mergeState: "dirty"})
	pr, err := cli.GetPR(context.Background(), testToken, "acme", "app", 12)
	if err != nil {
		t.Fatalf("GetPR: %v", err)
	}
	if pr.Owner != "acme" || pr.Name != "app" || pr.Number != 12 || pr.Title != "ship it" {
		t.Fatalf("identity: %+v", pr)
	}
	if pr.HTMLURL != "https://github.com/acme/app/pull/12" || pr.State != "open" || !pr.Draft {
		t.Fatalf("meta: %+v", pr)
	}
	if pr.HeadSHA != testSHA || pr.BaseRef != "main" || pr.HeadRef != "feat" {
		t.Fatalf("refs: %+v", pr)
	}
	if pr.ChangedFiles != 3 || pr.Additions != 10 || pr.Deletions != 2 {
		t.Fatalf("diffstat: %+v", pr)
	}
	if pr.Mergeable == nil || *pr.Mergeable || pr.MergeableState != "dirty" {
		t.Fatalf("mergeable: %+v", pr)
	}
}

func TestGetChecksVerdictPassedPendingFailedAndEmpty(t *testing.T) {
	ctx := context.Background()

	passed := startReadyGitHub(t, &readyMock{checkConclusion: "neutral", statusName: "legacy", statusState: "success"})
	st, err := passed.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("passed GetChecks: %v", err)
	}
	if st.Verdict != githubflow.CheckPassed || !st.Passed || st.Empty || st.State != githubflow.CISuccess {
		t.Fatalf("expected passed verdict, got %+v", st)
	}

	skipped := startReadyGitHub(t, &readyMock{checkConclusion: "skipped", combined: "pending", statusCount: 0})
	st, err = skipped.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("skipped GetChecks: %v", err)
	}
	if st.Verdict != githubflow.CheckPassed || st.Empty {
		t.Fatalf("skipped checks should pass, got %+v", st)
	}

	pending := startReadyGitHub(t, &readyMock{checkStatus: "in_progress", combined: "pending", statusCount: 1, statusName: "legacy", statusState: "pending"})
	st, err = pending.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("pending GetChecks: %v", err)
	}
	if st.Verdict != githubflow.CheckPending || st.Passed || st.State != githubflow.CIPending {
		t.Fatalf("expected pending verdict, got %+v", st)
	}

	empty := startReadyGitHub(t, &readyMock{emptyChecks: true, combined: "pending", statusCount: 0})
	st, err = empty.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("empty GetChecks: %v", err)
	}
	if !st.Empty || st.Verdict != githubflow.CheckPending || st.Passed {
		t.Fatalf("zero checks must stay pending, got %+v", st)
	}

	failed := startReadyGitHub(t, &readyMock{
		checkName: "lint", checkConclusion: "timed_out", checkURL: "https://github.com/acme/app/runs/9",
		combined: "failure", statusCount: 1, statusName: "legacy", statusState: "error", statusURL: "https://ci.example/legacy",
	})
	st, err = failed.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil {
		t.Fatalf("failed GetChecks: %v", err)
	}
	if st.Verdict != githubflow.CheckFailed || st.Passed || st.State != githubflow.CIFailure {
		t.Fatalf("expected failed verdict, got %+v", st)
	}
	if len(st.Failures) < 2 {
		t.Fatalf("expected check-run and status failures, got %+v", st.Failures)
	}
	got := map[string]githubflow.FailedCheck{}
	for _, f := range st.Failures {
		got[f.Name] = f
	}
	if got["lint"].Conclusion != "timed_out" || got["lint"].SummaryURL != "https://github.com/acme/app/runs/9" {
		t.Fatalf("check-run failure detail: %+v", got["lint"])
	}
	if got["legacy"].Conclusion != "error" || got["legacy"].SummaryURL != "https://ci.example/legacy" {
		t.Fatalf("commit status failure detail: %+v", got["legacy"])
	}

	cancelled := startReadyGitHub(t, &readyMock{checkConclusion: "cancelled", checkURL: "https://github.com/acme/app/runs/3"})
	st, err = cancelled.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil || st.Verdict != githubflow.CheckFailed || len(st.Failures) != 1 || st.Failures[0].Conclusion != "cancelled" {
		t.Fatalf("cancelled check: %+v err=%v", st, err)
	}

	action := startReadyGitHub(t, &readyMock{checkConclusion: "action_required"})
	st, err = action.GetChecks(ctx, testToken, "acme", "app", testSHA)
	if err != nil || st.Verdict != githubflow.CheckFailed {
		t.Fatalf("action_required: %+v err=%v", st, err)
	}
}

func TestVerifyReadyReasonCodes(t *testing.T) {
	ctx := context.Background()

	ok := startReadyGitHub(t, &readyMock{})
	got, err := ok.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil {
		t.Fatalf("ready VerifyReady: %v", err)
	}
	if !got.Ready || got.Reason != "" || got.HeadSHA != testSHA || got.PR == nil || got.Checks == nil || got.Checks.Verdict != githubflow.CheckPassed {
		t.Fatalf("expected ready, got %+v", got)
	}

	sha := startReadyGitHub(t, &readyMock{sha: otherSHA})
	got, err = sha.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonSHAChanged || got.HeadSHA != otherSHA {
		t.Fatalf("sha_changed: %+v err=%v", got, err)
	}

	conflict := startReadyGitHub(t, &readyMock{mergeable: boolPtr(false), mergeState: "dirty"})
	got, err = conflict.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonMergeConflict {
		t.Fatalf("merge_conflict: %+v err=%v", got, err)
	}

	failed := startReadyGitHub(t, &readyMock{checkConclusion: "failure", checkURL: "https://github.com/acme/app/runs/1"})
	got, err = failed.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonChecksFailed {
		t.Fatalf("checks_failed: %+v err=%v", got, err)
	}

	pending := startReadyGitHub(t, &readyMock{checkStatus: "queued", combined: "pending", statusCount: 1})
	got, err = pending.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonChecksPending {
		t.Fatalf("checks_pending: %+v err=%v", got, err)
	}

	empty := startReadyGitHub(t, &readyMock{emptyChecks: true, combined: "pending", statusCount: 0})
	got, err = empty.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonChecksPending {
		t.Fatalf("empty checks must be pending: %+v err=%v", got, err)
	}

	closed := startReadyGitHub(t, &readyMock{state: "closed"})
	got, err = closed.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonPRNotOpen {
		t.Fatalf("pr_not_open closed: %+v err=%v", got, err)
	}

	merged := startReadyGitHub(t, &readyMock{state: "closed", merged: true})
	got, err = merged.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonPRNotOpen {
		t.Fatalf("pr_not_open merged: %+v err=%v", got, err)
	}

	draft := startReadyGitHub(t, &readyMock{draft: true, mergeState: "draft"})
	got, err = draft.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonPRDraft {
		t.Fatalf("pr_draft: %+v err=%v", got, err)
	}

	unknown := startReadyGitHub(t, &readyMock{mergeState: "unknown"})
	got, err = unknown.VerifyReady(ctx, testToken, "acme", "app", 12, testSHA)
	if err != nil || got.Ready || got.Reason != githubflow.ReasonMergeabilityUnknown {
		t.Fatalf("mergeability_unknown: %+v err=%v", got, err)
	}
}
