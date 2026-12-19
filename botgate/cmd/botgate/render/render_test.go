package render_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

func TestRenderIdentityAndAsyncAccepted(t *testing.T) {
	meResp := &httpapi.Response{
		StatusCode: 200,
		Body:       []byte(`{"status":"completed","output":{"identity":{"id":"sales-bot","name":"Sales Bot","source":"local","roles":["bot","sales"],"channel_type":"sse"}}}`),
	}
	out := render.RenderResponse(render.ResponseMeta{Command: "me", Pipeline: "auth.me", Actor: "bot"}, meResp, nil, 100)
	for _, want := range []string{"sales-bot", "Sales Bot", "sse", "sales"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected identity card to contain %q, got:\n%s", want, out)
		}
	}

	asyncResp := &httpapi.Response{
		StatusCode: 202,
		Body:       []byte(`{"run_id":"run_123","status":"waiting"}`),
	}
	aOut := render.RenderResponse(render.ResponseMeta{Command: "cmd", Pipeline: "send-notice", Actor: "bot"}, asyncResp, nil, 100)
	for _, want := range []string{"Async Run Accepted", "run_123", "send-notice"} {
		if !strings.Contains(aOut, want) {
			t.Fatalf("expected async card to contain %q, got:\n%s", want, aOut)
		}
	}
}

func TestRenderWorksEmptyAndPopulated(t *testing.T) {
	emptyResp := &httpapi.Response{
		StatusCode: 200,
		Body:       []byte(`{"status":"completed","output":{"works":[]}}`),
	}
	if got := render.RenderResponse(render.ResponseMeta{Command: "works", Pipeline: "work.list"}, emptyResp, nil, 90); !strings.Contains(got, "No pending work items.") {
		t.Fatalf("expected empty works hint, got:\n%s", got)
	}

	popResp := &httpapi.Response{
		StatusCode: 200,
		Body:       []byte(`{"status":"completed","output":{"works":[{"id":"wrk_42","status":"pending","assignee":"ops-lead","prompt":"Approve notice","created_at":"2026-12-19T05:00:00Z"}]}}`),
	}
	got := render.RenderResponse(render.ResponseMeta{Command: "works", Pipeline: "work.list", Actor: "human"}, popResp, nil, 100)
	for _, want := range []string{"wrk_42", "pending", "ops-lead", "Approve notice"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected works table to contain %q, got:\n%s", want, got)
		}
	}

	vars := render.ExtractDynamicVars(render.ResponseMeta{Command: "works", Pipeline: "work.list"}, popResp)
	if vars["work_id"] != "wrk_42" {
		t.Fatalf("expected extracted work_id=wrk_42, got %#v", vars)
	}
}

func TestRenderInboxPipelinesErrorAndSSE(t *testing.T) {
	inboxResp := &httpapi.Response{
		StatusCode: 200,
		Body:       []byte(`{"status":"completed","output":{"messages":[{"id":"msg_1","kind":"run_completed","payload":{"reason":"notice_delivered"},"created_at":"2026-12-19T05:01:00Z"}]}}`),
	}
	if got := render.RenderResponse(render.ResponseMeta{Command: "inbox", Pipeline: "inbox.list"}, inboxResp, nil, 100); !strings.Contains(got, "run_completed") {
		t.Fatalf("expected inbox to contain run_completed, got:\n%s", got)
	}

	pipeResp := &httpapi.Response{
		StatusCode: 200,
		Body:       []byte(`{"status":"completed","output":{"pipelines":[{"name":"send-notice","kind":"command","mode":"async","inputs":{"to":"string"},"description":"Approval notice"}]}}`),
	}
	pOut := render.RenderResponse(render.ResponseMeta{Command: "query", Pipeline: "pipeline.list"}, pipeResp, nil, 100)
	for _, want := range []string{"send-notice", "command/async", "Approval notice"} {
		if !strings.Contains(pOut, want) {
			t.Fatalf("expected pipeline.list to contain %q, got:\n%s", want, pOut)
		}
	}

	errResp := &httpapi.Response{
		StatusCode: 403,
		Body:       []byte(`{"error":"guard denied: missing role"}`),
	}
	eOut := render.RenderResponse(render.ResponseMeta{Command: "cmd", Pipeline: "send-notice"}, errResp, errors.New("server returned HTTP 403"), 100)
	if !strings.Contains(eOut, "guard denied: missing role") || !strings.Contains(eOut, "403") {
		t.Fatalf("expected error box to contain detail and status, got:\n%s", eOut)
	}

	sseOut := render.RenderSSEEvent("sales-bot", channelsvc.SSEEvent{
		Event: "run_completed",
		ID:    "msg_9",
		Data:  `{"reason":"notice_delivered"}`,
	}, 90)
	if !strings.Contains(sseOut, "sales-bot") || !strings.Contains(sseOut, "notice_delivered") {
		t.Fatalf("expected SSE card to contain actor and payload, got:\n%s", sseOut)
	}
}
