package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/clientcfg"
)

func TestOpenReadsHumanConfigAndIgnoresGitHubToken(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_should_never_be_read")
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := clientcfg.Save(path, clientcfg.Config{GatewayURL: "http://127.0.0.1:9", AccessToken: "bg_human"}); err != nil {
		t.Fatal(err)
	}
	c, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.token != "bg_human" || c.api == nil {
		t.Fatalf("unexpected client: %+v", c)
	}
	if _, err := Open(path, "http://override.example"); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsMissingAccessToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := clientcfg.Save(path, clientcfg.Config{GatewayURL: "http://127.0.0.1:8080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, ""); err == nil {
		t.Fatal("expected missing access_token to fail")
	}
}

func TestPullTicketsParsesAntiSpoofPayloadAndLiveStatus(t *testing.T) {
	srv := newMockGate(t, mockState{
		messages: []map[string]any{{
			"id": "msg-1", "kind": "pr_release_approval",
			"payload": map[string]any{
				"flow_id": "flow-1", "repo": "acme/app", "pr_number": 12, "title": "ship it",
				"html_url": "https://github.com/acme/app/pull/12", "locked_head_sha": "abc123",
				"changed_files": 3, "additions": 10, "deletions": 2, "merge_method": "squash",
				"checks_summary": map[string]any{"verdict": "passed", "passed": true},
			},
		}, {
			"id": "msg-2", "kind": "wakeup", "payload": map[string]any{"event": "ignore"},
		}},
		flows: map[string]map[string]any{
			"flow-1": {"flow_id": "flow-1", "status": "pending", "head_sha": "abc123", "pr_number": 12, "merge_method": "squash"},
		},
	})
	defer srv.Close()

	c := New(srv.URL, "bg_human")
	if err := c.Healthz(context.Background()); err != nil {
		t.Fatal(err)
	}
	tickets, err := c.PullTickets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 1 {
		t.Fatalf("tickets=%d, want 1: %+v", len(tickets), tickets)
	}
	got := tickets[0]
	if got.FlowID != "flow-1" || got.Repo != "acme/app" || got.PRNumber != 12 || got.Title != "ship it" {
		t.Fatalf("ticket identity: %+v", got)
	}
	if got.HTMLURL == "" || got.LockedHeadSHA != "abc123" || got.ChangedFiles != 3 || got.Additions != 10 || got.Deletions != 2 {
		t.Fatalf("anti-spoof fields: %+v", got)
	}
	if got.MergeMethod != "squash" || got.Status != "pending" || !strings.Contains(got.ChecksSummary, "passed") {
		t.Fatalf("status/checks: %+v", got)
	}
}

func TestApproveAndRejectCallGatewayCommands(t *testing.T) {
	state := mockState{flows: map[string]map[string]any{
		"flow-1": {"flow_id": "flow-1", "status": "pending"},
	}}
	srv := newMockGate(t, state)
	defer srv.Close()
	c := New(srv.URL, "bg_human")

	approved, err := c.Approve(context.Background(), "flow-1", "lgtm")
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != "executed" {
		t.Fatalf("approve status=%q", approved.Status)
	}

	rejected, err := c.Reject(context.Background(), "flow-1", "needs tests")
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Status != "rejected" || rejected.Reason != "needs tests" {
		t.Fatalf("reject result: %+v", rejected)
	}

	flow, err := c.GetFlow(context.Background(), "flow-1")
	if err != nil {
		t.Fatal(err)
	}
	if flow.FlowID != "flow-1" {
		t.Fatalf("get flow: %+v", flow)
	}
}

func TestClientNeverTouchesSQLiteOrGitHubToken(t *testing.T) {
	src, err := os.ReadFile("client.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	for _, banned := range []string{"GITHUB_TOKEN", "sqlite", ".db"} {
		if strings.Contains(body, banned) {
			t.Fatalf("gateway client must not reference %s", banned)
		}
	}
}

type mockState struct {
	messages []map[string]any
	flows    map[string]map[string]any
}

func newMockGate(t *testing.T, state mockState) *httptest.Server {
	t.Helper()
	if state.flows == nil {
		state.flows = map[string]map[string]any{}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer bg_human" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var req struct {
			Pipeline string         `json:"pipeline"`
			Inputs   map[string]any `json:"inputs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var output map[string]any
		switch {
		case r.URL.Path == "/v1/query" && req.Pipeline == "notify.pull":
			output = map[string]any{"messages": state.messages}
		case r.URL.Path == "/v1/query" && req.Pipeline == "githubflow.get":
			id, _ := req.Inputs["flow_id"].(string)
			output = state.flows[id]
		case r.URL.Path == "/v1/command" && req.Pipeline == "githubflow.approve":
			id, _ := req.Inputs["flow_id"].(string)
			output = map[string]any{"flow_id": id, "status": "executed", "reason": req.Inputs["reason"]}
			state.flows[id] = output
		case r.URL.Path == "/v1/command" && req.Pipeline == "githubflow.reject":
			id, _ := req.Inputs["flow_id"].(string)
			output = map[string]any{"flow_id": id, "status": "rejected", "reason": req.Inputs["reason"]}
			state.flows[id] = output
		default:
			http.Error(w, "unexpected "+r.URL.Path+" "+req.Pipeline, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": output})
	}))
}
