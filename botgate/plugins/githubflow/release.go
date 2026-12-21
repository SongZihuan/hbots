package githubflowbinding

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	ghsvc "github.com/SongZihuan/hbots/botgate/pkg/services/githubflow"
)

func (b *Binding) runPoller(ctx context.Context, host plugin.Host) error {
	if host != nil {
		b.mu.Lock()
		b.gate = host.Gate()
		b.mu.Unlock()
	}
	ticker := time.NewTicker(b.cfg.PollInterval)
	defer ticker.Stop()
	defer func() { _ = b.close() }()
	for {
		b.pollOnce(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-b.wake:
		}
	}
}

func (b *Binding) kick() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (e *stepExec) release(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	token, err := resolveSecret(ctx, first(step, state, "token"), state, true)
	if err != nil {
		return nil, err
	}
	repo, err := repoOf(step, state)
	if err != nil {
		return nil, err
	}
	n := asInt(first(step, state, "pr_number"))
	method := strings.ToLower(str(first(step, state, "merge_method")))
	if method == "" {
		method = "squash"
	}
	if n <= 0 || (method != "merge" && method != "squash" && method != "rebase") {
		return nil, fmt.Errorf("%w: release requires pr_number and merge/squash/rebase", gate.ErrInvalidState)
	}
	pr, err := e.b.client.GetPR(ctx, token, repo.Owner, repo.Name, n)
	if err != nil {
		return nil, err
	}
	actor, runner := "", ""
	if state != nil && state.Vars != nil {
		actor, _ = state.Vars.Get(ctx, "runner", "actor_id")
	}
	if state != nil && state.Secrets != nil {
		runner, _ = state.Secrets.Get(ctx, "runner", "token")
	}
	botTarget := str(first(step, state, "bot_target"))
	if botTarget == "" {
		botTarget = actor
	}
	approver := str(first(step, state, "approver_target"))
	if approver == "" {
		approver = e.b.cfg.ApproverTarget
	}
	id := fmt.Sprintf("ghf_%d", time.Now().UnixNano())
	rec, err := e.b.store.PutFlow(ctx, &ghsvc.FlowRecord{
		ID: id, Status: ghsvc.StatusPolling, Requester: actor, MergeMethod: method, BotTarget: botTarget, ApproverTarget: approver, RunnerToken: runner,
		PollDeadline: time.Now().UTC().Add(e.b.cfg.PollTimeout),
		Lock:         ghsvc.ApprovalLock{Action: ghsvc.ActionMerge, Owner: repo.Owner, Name: repo.Name, PRNumber: n, HeadSHA: pr.HeadSHA},
		DedupKey:     fmt.Sprintf("release:%s/%s:%d:%d", repo.Owner, repo.Name, n, time.Now().UnixNano()),
	})
	if err != nil {
		return nil, err
	}
	e.b.tokens.Store(rec.ID, token)
	e.b.kick()
	out := flowOut(rec)
	out["accepted"] = true
	return out, nil
}

func (e *stepExec) settle(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	token, err := resolveSecret(ctx, first(step, state, "token"), state, true)
	if err != nil {
		return nil, err
	}
	id, err := flowID(step, state)
	if err != nil {
		return nil, err
	}
	rec, err := e.b.store.GetFlow(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec.Status == ghsvc.StatusExecuted {
		return flowOut(rec), nil
	}
	if rec.Status != ghsvc.StatusApproved {
		return nil, fmt.Errorf("%w: flow %s is %s", gate.ErrInvalidState, id, rec.Status)
	}
	ready, err := e.b.client.VerifyReady(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.PRNumber, rec.Lock.HeadSHA)
	if err != nil {
		return e.failNotify(ctx, rec, ghsvc.ReasonMergeFailed, err.Error())
	}
	if !ready.Ready {
		return e.failNotify(ctx, rec, ready.Reason, readyDetail(ready))
	}
	method := rec.MergeMethod
	if method == "" {
		method = str(first(step, state, "merge_method"))
	}
	got, err := ghsvc.ExecuteApproved(ctx, e.b.store, e.b.client, token, id, method)
	if err != nil {
		reason := ghsvc.ReasonMergeFailed
		if strings.Contains(err.Error(), "does not match approved SHA") {
			reason = ghsvc.ReasonSHAChanged
		}
		return e.failNotify(ctx, rec, reason, err.Error())
	}
	return flowOut(got), nil
}

func (e *stepExec) failNotify(ctx context.Context, rec *ghsvc.FlowRecord, reason, details string) (map[string]any, error) {
	_, _ = e.b.store.UpdateFlowIf(ctx, rec.ID, rec.Status, ghsvc.StatusFailed, reason)
	got, err := e.b.store.GetFlow(ctx, rec.ID)
	if err != nil {
		got = rec
		got.Status, got.Reason = ghsvc.StatusFailed, reason
	}
	e.b.notifyBot(ctx, got, reason, details)
	return flowOut(got), nil
}

func (b *Binding) pollOnce(ctx context.Context) {
	if err := b.open(); err != nil {
		return
	}
	flows, err := b.store.ListFlows(ctx)
	if err != nil {
		return
	}
	for _, rec := range flows {
		if ctx.Err() != nil {
			return
		}
		switch rec.Status {
		case ghsvc.StatusPolling:
			b.pollFlow(ctx, rec)
		case ghsvc.StatusPending, ghsvc.StatusFailed:
			if !rec.TicketSent && rec.BotTarget != "" {
				b.deliverPending(ctx, rec)
			}
		}
	}
}

func (b *Binding) pollFlow(ctx context.Context, rec *ghsvc.FlowRecord) {
	token := b.tokenOf(rec.ID)
	if token == "" {
		return
	}
	if !rec.PollDeadline.IsZero() && time.Now().UTC().After(rec.PollDeadline) {
		b.finishPoll(ctx, rec, ghsvc.ReasonPollTimeout, "check polling exceeded timeout")
		return
	}
	pr, err := b.client.GetPR(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.PRNumber)
	if err != nil {
		log.Printf("[githubflow] poll %s: %v", rec.ID, err)
		return
	}
	ready, err := b.client.VerifyReady(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.PRNumber, pr.HeadSHA)
	if err != nil {
		log.Printf("[githubflow] poll %s: %v", rec.ID, err)
		return
	}
	switch {
	case ready.Ready:
		rec.Lock.HeadSHA, rec.Status, rec.Reason = pr.HeadSHA, ghsvc.StatusPending, ""
		if err := b.store.SaveFlow(ctx, rec); err != nil {
			return
		}
		b.deliverPending(ctx, rec)
	case ghsvc.PollWait(ready.Reason):
		if rec.Lock.HeadSHA != pr.HeadSHA {
			rec.Lock.HeadSHA = pr.HeadSHA
			_ = b.store.SaveFlow(ctx, rec)
		}
	case ghsvc.PollStop(ready.Reason):
		b.finishPoll(ctx, rec, ready.Reason, readyDetail(ready))
	}
}

func (b *Binding) finishPoll(ctx context.Context, rec *ghsvc.FlowRecord, reason, details string) {
	rec.Status, rec.Reason = ghsvc.StatusFailed, reason
	_ = b.store.SaveFlow(ctx, rec)
	b.notifyBot(ctx, rec, reason, details)
}

func (b *Binding) deliverPending(ctx context.Context, rec *ghsvc.FlowRecord) {
	if rec.Status == ghsvc.StatusPending {
		token := b.tokenOf(rec.ID)
		pr, err := b.client.GetPR(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.PRNumber)
		if err != nil {
			return
		}
		st, _ := b.client.GetChecks(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.HeadSHA)
		payload := map[string]any{
			"flow_id": rec.ID, "repo": rec.Lock.Repo().FullName(), "pr_number": rec.Lock.PRNumber, "title": pr.Title, "html_url": pr.HTMLURL,
			"locked_head_sha": rec.Lock.HeadSHA, "changed_files": pr.ChangedFiles, "additions": pr.Additions, "deletions": pr.Deletions,
			"merge_method": rec.MergeMethod, "checks_summary": checksSummary(st),
		}
		if b.notify(ctx, rec, rec.ApproverTarget, "pr_release_approval", payload) {
			rec.TicketSent = true
			_ = b.store.SaveFlow(ctx, rec)
		}
		return
	}
	if rec.Status == ghsvc.StatusFailed {
		b.notifyBot(ctx, rec, rec.Reason, rec.Reason)
	}
}

func (b *Binding) notifyBot(ctx context.Context, rec *ghsvc.FlowRecord, reason, details string) {
	payload := map[string]any{"flow_id": rec.ID, "repo": rec.Lock.Repo().FullName(), "pr_number": rec.Lock.PRNumber, "head_sha": rec.Lock.HeadSHA, "reason": reason, "details": details}
	if rec.Status == ghsvc.StatusRejected {
		payload["reason"] = ghsvc.ReasonHumanRejected
	}
	if b.notify(ctx, rec, rec.BotTarget, "pr_release_failed", payload) {
		rec.TicketSent = true
		_ = b.store.SaveFlow(ctx, rec)
	}
}

func (b *Binding) notify(ctx context.Context, rec *ghsvc.FlowRecord, to, kind string, payload map[string]any) bool {
	b.mu.Lock()
	g := b.gate
	b.mu.Unlock()
	if g == nil || strings.TrimSpace(to) == "" || rec.RunnerToken == "" {
		return false
	}
	_, err := g.Command(ctx, gate.ExecuteRequest{PipelineName: "notify.send", Inputs: map[string]any{"to": to, "kind": kind, "payload": payload}, Secrets: map[string]string{"token": rec.RunnerToken}})
	if err != nil {
		log.Printf("[githubflow] notify %s -> %s: %v", rec.ID, to, err)
		return false
	}
	return true
}

func (b *Binding) tokenOf(id string) string {
	if v, ok := b.tokens.Load(id); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	return strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
}

func readyDetail(ready *ghsvc.ReadyReport) string {
	if ready == nil {
		return ""
	}
	if ready.Checks != nil && len(ready.Checks.Failures) > 0 {
		return fmt.Sprintf("%s: %s", ready.Checks.Failures[0].Name, ready.Checks.Failures[0].Conclusion)
	}
	if ready.HeadSHA != "" && ready.ExpectedSHA != "" && !strings.EqualFold(ready.HeadSHA, ready.ExpectedSHA) {
		return ready.HeadSHA
	}
	return ready.Reason
}

func checksSummary(st *ghsvc.ChecksStatus) map[string]any {
	if st == nil {
		return map[string]any{}
	}
	return map[string]any{"verdict": st.Verdict, "passed": st.Passed, "check_count": st.CheckCount, "status_count": st.StatusCount, "failures": st.Failures}
}
