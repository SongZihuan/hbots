package githubflow_test

import (
	"context"
	"encoding/json"
	"fmt"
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

type mockGitHub struct {
	prSHA           atomic.Value
	prETag          string
	checksETag      string
	statusETag      string
	checkStatus     string
	checkConclusion string
	combinedState   string
	prHits          atomic.Int32
	checkHits       atomic.Int32
	statusHits      atomic.Int32
	mergeHits       atomic.Int32
	releaseHits     atomic.Int32
	lastMergeSHA    atomic.Value
	lastAuth        atomic.Value
	forcePR304      atomic.Bool
}

func (m *mockGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		m.prHits.Add(1)
		m.lastAuth.Store(r.Header.Get("Authorization"))
		if inm := r.Header.Get("If-None-Match"); inm != "" && (inm == m.prETag || m.forcePR304.Load()) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		sha, _ := m.prSHA.Load().(string)
		w.Header().Set("ETag", m.prETag)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   12,
			"state":    "open",
			"merged":   false,
			"title":    "ship it",
			"html_url": "https://github.com/acme/app/pull/12",
			"head":     map[string]any{"sha": sha, "ref": "feat"},
			"base":     map[string]any{"ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		m.checkHits.Add(1)
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == m.checksETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", m.checksETag)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"check_runs": []map[string]any{{
				"name":       "ci",
				"status":     m.checkStatus,
				"conclusion": m.checkConclusion,
			}},
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		m.statusHits.Add(1)
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == m.statusETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", m.statusETag)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state":       m.combinedState,
			"sha":         r.PathValue("sha"),
			"total_count": 1,
			"statuses": []map[string]any{{
				"context": "legacy-ci",
				"state":   m.combinedState,
			}},
		})
	})
	mux.HandleFunc("PUT /repos/{owner}/{repo}/pulls/{number}/merge", func(w http.ResponseWriter, r *http.Request) {
		m.mergeHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		sha, _ := payload["sha"].(string)
		m.lastMergeSHA.Store(sha)
		current, _ := m.prSHA.Load().(string)
		if sha != "" && sha != current {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":"Head branch was modified"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": current, "merged": true, "message": "Pull Request successfully merged"})
	})
	mux.HandleFunc("POST /repos/{owner}/{repo}/releases", func(w http.ResponseWriter, r *http.Request) {
		m.releaseHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":               99,
			"tag_name":         payload["tag_name"],
			"name":             payload["name"],
			"target_commitish": payload["target_commitish"],
			"html_url":         "https://github.com/acme/app/releases/tag/v1.0.0",
		})
	})
	return mux
}

func newClient(t *testing.T, mock *mockGitHub) *githubflow.Client {
	t.Helper()
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	return githubflow.New(srv.URL, srv.Client())
}

func TestGetPRReturnsHeadSHA(t *testing.T) {
	mock := &mockGitHub{prETag: `"pr-1"`}
	mock.prSHA.Store("aaa111")
	c := newClient(t, mock)

	pr, err := c.GetPR(context.Background(), testToken, "acme", "app", 12)
	if err != nil {
		t.Fatalf("GetPR: %v", err)
	}
	if pr.HeadSHA != "aaa111" || pr.Number != 12 || pr.State != "open" {
		t.Fatalf("unexpected PR: %+v", pr)
	}
	if got, _ := mock.lastAuth.Load().(string); got != "Bearer "+testToken {
		t.Fatalf("expected bearer token injection, got %q", got)
	}
}

func TestEvaluateCIPendingSuccessFailure(t *testing.T) {
	pending := githubflow.EvaluateCI(
		[]githubflow.CheckRun{{Name: "ci", Status: "in_progress"}},
		githubflow.CombinedStatus{State: "pending", TotalCount: 1},
	)
	if pending.State != githubflow.CIPending || pending.Passed {
		t.Fatalf("expected pending, got %+v", pending)
	}

	ok := githubflow.EvaluateCI(
		[]githubflow.CheckRun{{Name: "ci", Status: "completed", Conclusion: "success"}},
		githubflow.CombinedStatus{State: "success", TotalCount: 1},
	)
	if ok.State != githubflow.CISuccess || !ok.Passed {
		t.Fatalf("expected success, got %+v", ok)
	}

	fail := githubflow.EvaluateCI(
		[]githubflow.CheckRun{{Name: "ci", Status: "completed", Conclusion: "failure"}},
		githubflow.CombinedStatus{State: "success", TotalCount: 1},
	)
	if fail.State != githubflow.CIFailure || fail.Passed {
		t.Fatalf("expected failure, got %+v", fail)
	}
}

func TestPollUsesETagAndReturnsNotModified(t *testing.T) {
	mock := &mockGitHub{
		prETag:        `"pr-1"`,
		checksETag:    `"chk-1"`,
		statusETag:    `"st-1"`,
		checkStatus:   "in_progress",
		combinedState: "pending",
	}
	mock.prSHA.Store("aaa111")
	c := newClient(t, mock)
	state := githubflow.NewPollState()

	first, err := c.Poll(context.Background(), testToken, "acme", "app", 12, state)
	if err != nil {
		t.Fatalf("first poll: %v", err)
	}
	if first.NotModified {
		t.Fatal("first poll should not be 304")
	}
	if first.PR.HeadSHA != "aaa111" || first.CI.Passed {
		t.Fatalf("unexpected first snapshot: %+v", first)
	}

	second, err := c.Poll(context.Background(), testToken, "acme", "app", 12, state)
	if err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if !second.NotModified {
		t.Fatalf("expected 304/not modified on unchanged poll, got %+v", second)
	}
	if mock.prHits.Load() != 2 {
		t.Fatalf("expected conditional PR GET on second poll, hits=%d", mock.prHits.Load())
	}
}

func TestPollDetectsCIChangeAfterNotModifiedPR(t *testing.T) {
	mock := &mockGitHub{
		prETag:        `"pr-1"`,
		checksETag:    `"chk-1"`,
		statusETag:    `"st-1"`,
		checkStatus:   "in_progress",
		combinedState: "pending",
	}
	mock.prSHA.Store("aaa111")
	c := newClient(t, mock)
	state := githubflow.NewPollState()

	if _, err := c.Poll(context.Background(), testToken, "acme", "app", 12, state); err != nil {
		t.Fatalf("first poll: %v", err)
	}

	mock.checksETag = `"chk-2"`
	mock.statusETag = `"st-2"`
	mock.checkStatus = "completed"
	mock.checkConclusion = "success"
	mock.combinedState = "success"

	changed, err := c.Poll(context.Background(), testToken, "acme", "app", 12, state)
	if err != nil {
		t.Fatalf("changed poll: %v", err)
	}
	if changed.NotModified {
		t.Fatal("CI change must not be reported as not modified")
	}
	if !changed.CI.Passed || changed.CI.State != githubflow.CISuccess {
		t.Fatalf("expected CI success after change, got %+v", changed.CI)
	}
}

func TestMergePRAllowsMatchingSHA(t *testing.T) {
	mock := &mockGitHub{prETag: `"pr-1"`}
	mock.prSHA.Store("aaa111")
	c := newClient(t, mock)

	res, err := c.MergePR(context.Background(), testToken, "acme", "app", 12, "aaa111", "squash")
	if err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	if !res.Merged {
		t.Fatalf("expected merged result, got %+v", res)
	}
	if mock.mergeHits.Load() != 1 {
		t.Fatalf("expected merge API call, hits=%d", mock.mergeHits.Load())
	}
}

func TestMergePRRejectsMismatchedSHA(t *testing.T) {
	mock := &mockGitHub{prETag: `"pr-1"`}
	mock.prSHA.Store("bbb222")
	c := newClient(t, mock)

	_, err := c.MergePR(context.Background(), testToken, "acme", "app", 12, "aaa111", "merge")
	if err == nil {
		t.Fatal("expected SHA mismatch error")
	}
	if !strings.Contains(err.Error(), "aaa111") || !strings.Contains(err.Error(), "bbb222") {
		t.Fatalf("mismatch error should name both SHAs, got %v", err)
	}
	if mock.mergeHits.Load() != 0 {
		t.Fatal("mismatched SHA must not call GitHub merge")
	}
	if !strings.Contains(err.Error(), gate.ErrInvalidState.Error()) && !isInvalidState(err) {
		t.Fatalf("expected invalid state, got %v", err)
	}
}

func TestCreateReleaseLocksTargetSHA(t *testing.T) {
	mock := &mockGitHub{prETag: `"pr-1"`}
	mock.prSHA.Store("aaa111")
	c := newClient(t, mock)

	rel, err := c.CreateRelease(context.Background(), testToken, "acme", "app", githubflow.ReleaseRequest{
		TagName:         "v1.0.0",
		Name:            "v1.0.0",
		TargetCommitish: "aaa111",
		ExpectedSHA:     "aaa111",
		PRNumber:        12,
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	if rel.TagName != "v1.0.0" {
		t.Fatalf("unexpected release: %+v", rel)
	}

	_, err = c.CreateRelease(context.Background(), testToken, "acme", "app", githubflow.ReleaseRequest{
		TagName:         "v1.0.1",
		TargetCommitish: "aaa111",
		ExpectedSHA:     "deadbeef",
		PRNumber:        12,
	})
	if err == nil {
		t.Fatal("expected release SHA mismatch")
	}
	if mock.releaseHits.Load() != 1 {
		t.Fatalf("mismatched release must not call GitHub, hits=%d", mock.releaseHits.Load())
	}
}

func TestGetCIPaginatesCheckRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			page := r.URL.Query().Get("page")
			runs := make([]map[string]any, 0, 100)
			if page == "" || page == "1" {
				for i := 0; i < 100; i++ {
					runs = append(runs, map[string]any{"name": fmt.Sprintf("ok-%d", i), "status": "completed", "conclusion": "success"})
				}
			} else {
				runs = append(runs, map[string]any{"name": "late-fail", "status": "completed", "conclusion": "failure"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 101, "check_runs": runs})
		case strings.HasSuffix(r.URL.Path, "/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := githubflow.New(srv.URL, srv.Client())
	ci, err := c.GetCI(context.Background(), testToken, "acme", "app", "abc")
	if err != nil {
		t.Fatalf("GetCI: %v", err)
	}
	if ci.Passed || ci.State != githubflow.CIFailure {
		t.Fatalf("expected paginated failure to fail CI, got %+v", ci)
	}
	if ci.CheckCount != 101 {
		t.Fatalf("expected 101 check runs, got %d", ci.CheckCount)
	}
}

func TestGetCIRejectsTruncatedCheckRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			runs := make([]map[string]any, 0, 100)
			for i := 0; i < 100; i++ {
				runs = append(runs, map[string]any{"name": fmt.Sprintf("ok-%d", i), "status": "completed", "conclusion": "success"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2001, "check_runs": runs})
		case strings.HasSuffix(r.URL.Path, "/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := githubflow.New(srv.URL, srv.Client())
	_, err := c.GetCI(context.Background(), testToken, "acme", "app", "abc")
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("expected truncated check-runs error, got %v", err)
	}
}

func TestErrorsNeverContainToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
	}))
	t.Cleanup(srv.Close)
	c := githubflow.New(srv.URL, srv.Client())

	_, err := c.GetPR(context.Background(), testToken, "acme", "app", 12)
	if err == nil {
		t.Fatal("expected unauthorized error")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("token leaked in error: %v", err)
	}
}

func isInvalidState(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "invalid state") || strings.Contains(err.Error(), "SHA"))
}
