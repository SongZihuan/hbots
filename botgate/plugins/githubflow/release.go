package githubflowbinding

import (
	"context"
	"errors"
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
	actor := ""
	if state != nil && state.Vars != nil {
		actor, _ = state.Vars.Get(ctx, "runner", "actor_id")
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
		ID: id, Status: ghsvc.StatusPolling, Requester: actor, MergeMethod: method, BotTarget: botTarget, ApproverTarget: approver,
		Mode: ghsvc.ModeRelease, AutoSettle: true, PollDeadline: time.Now().UTC().Add(e.b.cfg.PollTimeout),
		Lock:     ghsvc.ApprovalLock{Action: ghsvc.ActionMerge, Owner: repo.Owner, Name: repo.Name, PRNumber: n, HeadSHA: pr.HeadSHA},
		DedupKey: fmt.Sprintf("release:%s/%s:%d:%d", repo.Owner, repo.Name, n, time.Now().UnixNano()),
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
	return e.settleFlow(ctx, token, id, str(first(step, state, "merge_method")))
}

func (e *stepExec) settleFlow(ctx context.Context, token, id, mergeMethod string) (map[string]any, error) {
	ctx, unlock := ghsvc.LockFlow(ctx, id)
	defer unlock()
	rec, err := e.b.store.GetFlow(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec.Status == ghsvc.StatusExecuted || rec.Status == ghsvc.StatusFailed {
		return flowOut(rec), nil
	}
	if rec.Status != ghsvc.StatusApproved && rec.Status != ghsvc.StatusSettling {
		return nil, fmt.Errorf("%w: flow %s is %s", gate.ErrInvalidState, id, rec.Status)
	}
	if rec.Status == ghsvc.StatusApproved {
		ok, err := e.b.store.UpdateFlowIf(ctx, id, ghsvc.StatusApproved, ghsvc.StatusSettling, "settling")
		if err != nil {
			return nil, err
		}
		if !ok {
			rec, err = e.b.store.GetFlow(ctx, id)
			if err != nil {
				return nil, err
			}
			if rec.Status == ghsvc.StatusExecuted || rec.Status == ghsvc.StatusFailed {
				return flowOut(rec), nil
			}
			if rec.Status != ghsvc.StatusSettling {
				return nil, fmt.Errorf("%w: flow %s is %s", gate.ErrInvalidState, id, rec.Status)
			}
		} else {
			rec.Status = ghsvc.StatusSettling
		}
	}
	ready, err := e.b.client.VerifyReady(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.PRNumber, rec.Lock.HeadSHA)
	if err != nil {
		e.revertSettling(ctx, rec.ID)
		return nil, err
	}
	if !ready.Ready {
		if ready.Reason == ghsvc.ReasonPRNotOpen {
			if pr, getErr := e.b.client.GetPR(ctx, token, rec.Lock.Owner, rec.Lock.Name, rec.Lock.PRNumber); getErr == nil && pr.Merged && strings.EqualFold(pr.HeadSHA, rec.Lock.HeadSHA) {
				got, execErr := ghsvc.ExecuteApproved(ctx, e.b.store, e.b.client, token, id, rec.MergeMethod)
				if execErr == nil {
					return flowOut(got), nil
				}
				if interrupted(ctx, execErr) {
					e.revertSettling(ctx, rec.ID)
					return nil, execErr
				}
			}
		}
		return e.failNotify(ctx, rec, ready.Reason, readyDetail(ready))
	}
	method := rec.MergeMethod
	if method == "" {
		method = mergeMethod
	}
	got, err := ghsvc.ExecuteApproved(ctx, e.b.store, e.b.client, token, id, method)
	if err != nil {
		if interrupted(ctx, err) {
			e.revertSettling(ctx, rec.ID)
			return nil, err
		}
		reason := ghsvc.ReasonMergeFailed
		if strings.Contains(err.Error(), "does not match approved SHA") {
			reason = ghsvc.ReasonSHAChanged
		}
		return e.failNotify(ctx, rec, reason, err.Error())
	}
	return flowOut(got), nil
}

func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (e *stepExec) revertSettling(ctx context.Context, id string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, _ = e.b.store.UpdateFlowIf(rctx, id, ghsvc.StatusSettling, ghsvc.StatusApproved, "retry")
}

func (e *stepExec) failNotify(ctx context.Context, rec *ghsvc.FlowRecord, reason, details string) (map[string]any, error) {
	from := rec.Status
	if from != ghsvc.StatusSettling && from != ghsvc.StatusApproved {
		from = ghsvc.StatusSettling
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, _ = e.b.store.UpdateFlowIf(rctx, rec.ID, from, ghsvc.StatusFailed, reason)
	got, err := e.b.store.GetFlow(rctx, rec.ID)
	if err != nil {
		return nil, err
	}
	if got.Status == ghsvc.StatusExecuted {
		return flowOut(got), nil
	}
	if got.Status == ghsvc.StatusFailed {
		e.b.notifyBot(ctx, got, reason, details)
	}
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
		case ghsvc.StatusSettling:
			if rec.ReleaseLoop() {
				b.resumeSettle(ctx, rec)
			}
		case ghsvc.StatusPending, ghsvc.StatusFailed:
			if !rec.TicketSent && rec.ReleaseLoop() {
				b.deliverPending(ctx, rec)
			}
		}
	}
}

func (b *Binding) resumeSettle(ctx context.Context, rec *ghsvc.FlowRecord) {
	token := b.tokenOf(rec.ID)
	if token == "" {
		return
	}
	_, _ = (&stepExec{b: b, t: "githubflow.settle"}).settleFlow(ctx, token, rec.ID, rec.MergeMethod)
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
		next := *rec
		next.Lock.HeadSHA, next.Status, next.Reason = pr.HeadSHA, ghsvc.StatusPending, ""
		ok, err := b.store.SaveFlowIf(ctx, &next, ghsvc.StatusPolling)
		if err != nil || !ok {
			return
		}
		b.deliverPending(ctx, &next)
	case ghsvc.PollWait(ready.Reason):
		if rec.Lock.HeadSHA != pr.HeadSHA {
			next := *rec
			next.Lock.HeadSHA = pr.HeadSHA
			_, _ = b.store.SaveFlowIf(ctx, &next, ghsvc.StatusPolling)
		}
	case ghsvc.PollStop(ready.Reason):
		b.finishPoll(ctx, rec, ready.Reason, readyDetail(ready))
	}
}

func (b *Binding) finishPoll(ctx context.Context, rec *ghsvc.FlowRecord, reason, details string) {
	ok, err := b.store.UpdateFlowIf(ctx, rec.ID, ghsvc.StatusPolling, ghsvc.StatusFailed, reason)
	if err != nil || !ok {
		return
	}
	got, err := b.store.GetFlow(ctx, rec.ID)
	if err != nil {
		return
	}
	b.notifyBot(ctx, got, reason, details)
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
		if b.notify(ctx, rec.ApproverTarget, "pr_release_approval", payload) {
			_, _ = b.store.MarkTicketSentIf(ctx, rec.ID, ghsvc.StatusPending)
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
	if b.notify(ctx, rec.BotTarget, "pr_release_failed", payload) {
		_, _ = b.store.MarkTicketSentIf(ctx, rec.ID, rec.Status)
	}
}

func (b *Binding) notify(ctx context.Context, to, kind string, payload map[string]any) bool {
	if strings.TrimSpace(to) == "" {
		return false
	}
	b.mu.Lock()
	n := b.notifier
	b.mu.Unlock()
	if n == nil {
		return false
	}
	if err := n.Notify(ctx, to, kind, payload); err != nil {
		log.Printf("[githubflow] notify %s: %v", to, err)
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
