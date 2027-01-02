package approval_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/approval"
	"github.com/SongZihuan/hbots/hbots/internal/client/config"
)

func TestOpenReadsHumanConfigAndIgnoresGitHubToken(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_should_never_be_read")
	srv := newMockGate(t, mockState{})
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := config.Save(path, config.Config{GatewayURL: srv.URL, AccessToken: "bg_human"}); err != nil {
		t.Fatal(err)
	}
	c, err := approval.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.GatewayURL() != srv.URL {
		t.Fatalf("gateway url=%q, want %q", c.GatewayURL(), srv.URL)
	}
	// 模拟网关只接受 Bearer bg_human，成功即证明使用的是配置文件令牌而非 GITHUB_TOKEN。
	if _, err := c.PullTickets(context.Background()); err != nil {
		t.Fatalf("pull with config token: %v", err)
	}

	if err := config.Save(path, config.Config{GatewayURL: "http://127.0.0.1:9", AccessToken: "bg_human"}); err != nil {
		t.Fatal(err)
	}
	overridden, err := approval.Open(path, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if overridden.GatewayURL() != srv.URL {
		t.Fatalf("override gateway url=%q, want %q", overridden.GatewayURL(), srv.URL)
	}
	if _, err := overridden.PullTickets(context.Background()); err != nil {
		t.Fatalf("pull with overridden url: %v", err)
	}
}

func TestOpenRejectsMissingAccessToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hbots")
	path := filepath.Join(dir, "config.yaml")
	if err := config.Save(path, config.Config{GatewayURL: "http://127.0.0.1:8080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := approval.Open(path, ""); err == nil {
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
				"checks_summary": map[string]any{"verdict": "passed", "passed": true, "check_count": 4, "failures": []any{}},
			},
		}, {
			"id": "msg-2", "kind": "wakeup", "payload": map[string]any{"event": "ignore"},
		}},
		flows: map[string]map[string]any{
			"flow-1": {"flow_id": "flow-1", "status": "pending", "owner": "acme", "repo": "app", "head_sha": "abc123", "pr_number": 12, "merge_method": "squash", "requester": "bot-1", "mode": "release"},
		},
	})
	defer srv.Close()

	c := approval.New(srv.URL, "bg_human")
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
	if got.MergeMethod != "squash" || got.Status != "pending" || !strings.Contains(got.ChecksSummary, "passed") || !strings.Contains(got.ChecksSummary, "4 checks") {
		t.Fatalf("status/checks: %+v", got)
	}
	if got.Requester != "bot-1" || got.Mode != "release" {
		t.Fatalf("flow metadata: %+v", got)
	}
}

func TestPullTicketsSummarizesCheckFailures(t *testing.T) {
	msg := func(id, flowID string, pr int, checks any) map[string]any {
		m := approvalMsg(id, flowID, pr)
		m["payload"].(map[string]any)["checks_summary"] = checks
		return m
	}
	srv := newMockGate(t, mockState{
		messages: []map[string]any{
			msg("msg-1", "flow-1", 1, map[string]any{
				"verdict":     "failed",
				"check_count": 3,
				"failures":    []any{map[string]any{"name": "lint"}, map[string]any{"name": "unit"}},
			}),
			msg("msg-2", "flow-2", 2, map[string]any{
				"verdict":     "failed",
				"check_count": 1,
				"failures":    []any{map[string]any{"Name": "lint"}},
			}),
		},
		flows: map[string]map[string]any{
			"flow-1": flowRec("flow-1", "pending", 1),
			"flow-2": flowRec("flow-2", "pending", 2),
		},
	})
	defer srv.Close()
	tickets, err := approval.New(srv.URL, "bg_human").PullTickets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, ticket := range tickets {
		got[ticket.FlowID] = ticket.ChecksSummary
	}
	if got["flow-1"] != "failed · 3 checks · 失败: lint,unit" {
		t.Fatalf("checks summary=%q", got["flow-1"])
	}
	if got["flow-2"] != "failed · 1 checks · 失败: lint" {
		t.Fatalf("exported failure name summary=%q", got["flow-2"])
	}
}

func TestApplyFlowClearsEmptyAuthoritativeSnapshot(t *testing.T) {
	ticket := approval.Ticket{FlowID: "flow-1", LockedHeadSHA: "notify-sha", MergeMethod: "squash", PRNumber: 12, Status: "pending"}
	got := approval.ApplyFlow(ticket, approval.Flow{FlowID: "flow-1", Status: "pending"})
	if got.LockedHeadSHA != "" || got.MergeMethod != "" || got.PRNumber != 0 {
		t.Fatalf("empty authoritative snapshot leaked notify values: %+v", got)
	}
}

func TestApproveAndRejectCallGatewayCommands(t *testing.T) {
	state := mockState{flows: map[string]map[string]any{
		"flow-1": {"flow_id": "flow-1", "status": "pending"},
	}}
	srv := newMockGate(t, state)
	defer srv.Close()
	c := approval.New(srv.URL, "bg_human")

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

func TestPullInboxPaginatesAndShowsNewestFirst(t *testing.T) {
	var messages []map[string]any
	flows := map[string]map[string]any{}
	for i := 1; i <= 51; i++ {
		id := fmt.Sprintf("msg-%02d", i)
		flowID := fmt.Sprintf("flow-%02d", i)
		messages = append(messages, map[string]any{
			"id": id, "kind": "pr_release_approval",
			"payload": map[string]any{"flow_id": flowID, "repo": "acme/app", "pr_number": i, "locked_head_sha": "sha", "merge_method": "squash", "title": flowID},
		})
		status := "executed"
		if i == 51 {
			status = "pending"
		}
		flows[flowID] = map[string]any{"flow_id": flowID, "status": status, "owner": "acme", "repo": "app", "pr_number": i, "head_sha": "sha", "merge_method": "squash"}
	}
	srv := newMockGate(t, mockState{messages: messages, flows: flows})
	defer srv.Close()
	tickets, err := approval.New(srv.URL, "bg_human").PullTickets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 1 || tickets[0].FlowID != "flow-51" {
		t.Fatalf("want newest pending ticket, got %+v", tickets)
	}
}

func TestPullInboxKeepsInterruptedApprovals(t *testing.T) {
	srv := newMockGate(t, mockState{
		messages: []map[string]any{
			approvalMsg("msg-a", "flow-a", 1),
			approvalMsg("msg-b", "flow-b", 2),
			approvalMsg("msg-c", "flow-c", 3),
		},
		flows: map[string]map[string]any{
			"flow-a": flowRec("flow-a", "approved", 1),
			"flow-b": flowRec("flow-b", "settling", 2),
			"flow-c": flowRec("flow-c", "executed", 3),
		},
	})
	defer srv.Close()
	tickets, err := approval.New(srv.URL, "bg_human").PullTickets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 2 || tickets[0].Status != "settling" || tickets[1].Status != "approved" {
		t.Fatalf("interrupted approvals: %+v", tickets)
	}
}

func TestPullInboxKeepsEarlierMatchingTicketWhenLaterNotifySpoofs(t *testing.T) {
	srv := newMockGate(t, mockState{
		messages: []map[string]any{
			approvalMsg("msg-ok", "flow-1", 12),
			{
				"id": "msg-spoof", "kind": "pr_release_approval",
				"payload": map[string]any{"flow_id": "flow-1", "repo": "evil/other", "pr_number": 99, "locked_head_sha": "deadbeef", "merge_method": "merge", "title": "spoof"},
			},
		},
		flows: map[string]map[string]any{"flow-1": flowRec("flow-1", "pending", 12)},
	})
	defer srv.Close()
	tickets, err := approval.New(srv.URL, "bg_human").PullTickets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 1 || tickets[0].FlowID != "flow-1" || tickets[0].Repo != "acme/app" || tickets[0].PRNumber != 12 {
		t.Fatalf("later spoof hid valid ticket: %+v", tickets)
	}
}

func TestPullInboxUsesAuthoritativeFlowAndDropsSpoofedNotify(t *testing.T) {
	srv := newMockGate(t, mockState{
		messages: []map[string]any{{
			"id": "msg-spoof", "kind": "pr_release_approval",
			"payload": map[string]any{"flow_id": "flow-1", "repo": "evil/other", "pr_number": 99, "locked_head_sha": "deadbeef", "merge_method": "merge", "title": "spoof"},
		}},
		flows: map[string]map[string]any{
			"flow-1": flowRec("flow-1", "pending", 12),
		},
	})
	defer srv.Close()
	inbox, err := approval.New(srv.URL, "bg_human").PullInbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Tickets) != 0 {
		t.Fatalf("spoofed ticket should be dropped: %+v", inbox.Tickets)
	}
	if !strings.Contains(inbox.Warning, "不一致") {
		t.Fatalf("missing spoof warning: %q", inbox.Warning)
	}
}

func TestPullInboxSkipsFailedLookupWithoutPendingFallback(t *testing.T) {
	srv := newMockGate(t, mockState{
		messages: []map[string]any{approvalMsg("msg-1", "flow-1", 12)},
		flows:    map[string]map[string]any{"flow-1": flowRec("flow-1", "executed", 12)},
		getErr:   map[string]bool{"flow-1": true},
	})
	defer srv.Close()
	inbox, err := approval.New(srv.URL, "bg_human").PullInbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Tickets) != 0 {
		t.Fatalf("failed lookup must not show pending: %+v", inbox.Tickets)
	}
	if !strings.Contains(inbox.Warning, "状态查询失败") {
		t.Fatalf("missing lookup warning: %q", inbox.Warning)
	}
}

func approvalMsg(id, flowID string, pr int) map[string]any {
	return map[string]any{
		"id": id, "kind": "pr_release_approval",
		"payload": map[string]any{"flow_id": flowID, "repo": "acme/app", "pr_number": pr, "locked_head_sha": "abc123", "merge_method": "squash", "title": "ship it"},
	}
}

func flowRec(id, status string, pr int) map[string]any {
	return map[string]any{"flow_id": id, "status": status, "owner": "acme", "repo": "app", "pr_number": pr, "head_sha": "abc123", "merge_method": "squash"}
}

type mockState struct {
	messages []map[string]any
	flows    map[string]map[string]any
	getErr   map[string]bool
}

func pageMessages(all []map[string]any, inputs map[string]any) []map[string]any {
	after, _ := inputs["after"].(string)
	limit := 50
	if n, ok := inputs["limit"].(float64); ok && n > 0 {
		limit = int(n)
	}
	start := 0
	if after != "" {
		for i, msg := range all {
			if msg["id"] == after {
				start = i + 1
				break
			}
		}
	}
	if start > len(all) {
		return nil
	}
	end := start + limit
	if end > len(all) {
		end = len(all)
	}
	return all[start:end]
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
			output = map[string]any{"messages": pageMessages(state.messages, req.Inputs)}
		case r.URL.Path == "/v1/query" && req.Pipeline == "githubflow.get":
			id, _ := req.Inputs["flow_id"].(string)
			if state.getErr[id] {
				http.Error(w, `{"error":"lookup failed"}`, http.StatusBadGateway)
				return
			}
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
